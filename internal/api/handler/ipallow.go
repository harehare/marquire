package handler

// Per-organization IP allowlists.

import (
	"context"
	"github.com/harehare/marquire/internal/ids"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

// parseCIDR reads a range or a single address, in its canonical form.
func parseCIDR(s string) (netip.Prefix, bool) {
	s = strings.TrimSpace(s)
	if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
		a = a.Unmap()
		return netip.PrefixFrom(a, a.BitLen()), true
	}

	p, err := netip.ParsePrefix(s)
	if err != nil || p.Addr().Is4In6() {
		return netip.Prefix{}, false
	}

	return p.Masked(), true
}

// addressAllowed reports whether ip is in the list. An empty list allows any address; an address
// that cannot be read is in no range.
func addressAllowed(list []string, ip string) bool {
	if len(list) == 0 {
		return true
	}

	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	a = a.Unmap().WithZone("")

	for _, c := range list {
		if p, ok := parseCIDR(c); ok && p.Contains(a) {
			return true
		}
	}

	return false
}

func errAddress(ip string) *Error {
	return newError(http.StatusForbidden, problem.IPNotAllowed, "Forbidden", "this organization accepts requests only from its allowed addresses; yours is "+ip)
}

func errTokenAddress(ip string) *Error {
	return newError(http.StatusForbidden, problem.IPNotAllowed, "Forbidden", "this token can be used only from its allowed addresses; yours is "+ip)
}

// refused says why the caller's organization does not take this request, if it does not.
func (p *principal) refused(method, path string) *Error {
	switch {
	case p.tokenRefusedIP != "":
		return errTokenAddress(p.tokenRefusedIP)
	case p.refusedIP != "" && !allowedElsewhere(p, method, path):
		return errAddress(p.refusedIP)
	case p.needsMFA && !allowedElsewhere(p, method, path) && !setsUpMFA(p, method, path):
		return errOrgMFA()
	case p.needsSSO && !allowedElsewhere(p, method, path):
		return errOrgSSO(p.OrgID)
	case p.suspended && !allowedElsewhere(p, method, path) && !mayLookAndDelete(p, method, path):
		return errSuspended()
	}

	return nil
}

func errUserSuspended() *Error {
	return newError(http.StatusForbidden, problem.UserSuspended, "Forbidden", "this account has been suspended. Contact the service operator")
}

func errSuspended() *Error {
	return newError(http.StatusForbidden, problem.OrgSuspended, "Forbidden", "this organization has been suspended; its data is closed, and signing in, looking around and deleting are still open. Contact the service operator")
}

// mayLookAndDelete is what someone signed in to a suspended organization may still do: read
// everything but the contents of backups, and delete.
func mayLookAndDelete(p *principal, method, path string) bool {
	if p.Kind != store.TokenSession {
		return false
	}

	switch {
	case path == "/backups/{id}/export" || path == "/backups/{id}/download":
		return false
	}

	return method == http.MethodGet || method == http.MethodDelete
}

func setsUpMFA(p *principal, method, path string) bool {
	return p.Kind == store.TokenSession && method == http.MethodPost && (path == "/mfa/totp/setup" || path == "/mfa/totp/confirm" || path == "/sessions/confirm")
}

// allowedElsewhere are the few things someone signed in to an organization that refuses them may
// still do: see who they are, move to another organization and sign out. Without them the console
// could not be used for any other.
func allowedElsewhere(p *principal, method, path string) bool {
	if p.Kind != store.TokenSession {
		return false
	}

	switch {
	case method == http.MethodGet && (path == "/me" || path == "/orgs"):
		return true
	case method == http.MethodPost && path == "/tokens": // CreateToken allows only a switch
		return true
	}

	return method == http.MethodDelete && path == "/sessions/{id}"
}

func (s *Server) GetIpAllowlist(ctx context.Context, req gen.GetIpAllowlistRequestObject) (gen.GetIpAllowlistResponseObject, error) {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	o, err := s.cfg.Store.GetOrg(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}

	return gen.GetIpAllowlist200JSONResponse{Cidrs: append([]string{}, o.AllowedCIDRs...), YourIp: clientIP(ctx)}, nil
}

func (s *Server) SetIpAllowlist(ctx context.Context, req gen.SetIpAllowlistRequestObject) (gen.SetIpAllowlistResponseObject, error) {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	if err := s.needConfirmed(ctx, p); err != nil {
		return nil, err
	}

	list := []string{}
	seen := map[string]bool{}
	for _, raw := range req.Body.Cidrs {
		c, ok := parseCIDR(raw)
		if !ok {
			return nil, errInvalid("cidrs", "not an address or CIDR range: "+raw)
		}

		if !seen[c.String()] {
			seen[c.String()] = true
			list = append(list, c.String())
		}
	}

	ip := clientIP(ctx)
	if !addressAllowed(list, ip) {
		return nil, errInvalid("cidrs", "the list does not include your own address, "+ip+", so saving it would lock you out")
	}

	var was []string

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		org, err := tx.GetOrg(ctx, p.OrgID)
		if err != nil {
			return err
		}
		was = org.AllowedCIDRs

		if err := tx.SetOrgAllowedCIDRs(ctx, p.OrgID, list); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditOrgIPAllowlist, p.OrgID.Resource(), "allowed "+strings.Join(list, " "))
	})
	if err != nil {
		return nil, err
	}

	if !slices.Equal(was, list) {
		s.notifyOrgSecurity(ctx, p, "", "The addresses the organization can be used from were changed.\n\nBefore: "+addressList(was)+"\nNow:    "+addressList(list))
	}

	return gen.SetIpAllowlist200JSONResponse{Cidrs: list, YourIp: ip}, nil
}

func addressList(cidrs []string) string {
	if len(cidrs) == 0 {
		return "any address"
	}

	return strings.Join(cidrs, ", ")
}
