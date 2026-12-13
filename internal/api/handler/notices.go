package handler

// Mail that lets an account's owner notice use they did not make.

import (
	"context"
	"github.com/harehare/marquire/internal/ids"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/store"
)

// newSignInSource reports whether userID has signed in before, but never from ip. It is asked
// before the new session is stored. A failure to find out only costs the notice.
func (s *Server) newSignInSource(ctx context.Context, st store.Store, userID, ip string) bool {
	seen, err := st.SessionAddresses(ctx, userID)
	if err != nil {
		s.cfg.Logger.ErrorContext(ctx, "sign-in notice", slog.Any("err", err))
		return false
	}

	for _, a := range seen {
		if rateKey(a) == rateKey(ip) {
			return false
		}
	}

	return len(seen) > 0
}

func (s *Server) notify(ctx context.Context, to, subject, body string) {
	if err := s.cfg.Mailer.Send(ctx, mail.Message{To: to, Subject: subject, Body: body}); err != nil {
		s.cfg.Logger.ErrorContext(ctx, "send notice", "subject", subject, slog.Any("err", err))
	}
}

func (s *Server) notifySignIn(ctx context.Context, to string) {
	s.notify(ctx, to, "New sign-in to your Marquire account",
		"Your account was signed in to from an address it has not been used from before.\n\n"+
			"Time:    "+s.cfg.Now().UTC().Format(time.RFC1123)+"\n"+
			"Address: "+clientIP(ctx)+"\n"+
			"Client:  "+strconv.Quote(userAgent(ctx))+"\n\n"+
			"If this was you, there is nothing to do. If not, change your password, sign out other sessions and turn on multi-factor authentication.")
}

func (s *Server) notifyConnected(ctx context.Context, userID string, orgID ids.OrgID, name, publisher string, databases int, write bool) {
	u, err := s.cfg.Store.GetUser(ctx, userID)
	if err != nil {
		s.cfg.Logger.ErrorContext(ctx, "connection notice", slog.Any("err", err))
		return
	}

	org, err := s.cfg.Store.GetOrg(ctx, orgID)
	if err != nil {
		s.cfg.Logger.ErrorContext(ctx, "connection notice", slog.Any("err", err))
		return
	}

	if publisher == "" {
		publisher = "not verified"
	}

	what, which := "read", "all databases"
	if write {
		what = "read and change"
	}

	if databases > 0 {
		which = strconv.Itoa(databases) + " chosen database(s)"
	}

	s.notify(ctx, u.Email, "An application was connected to your Marquire account",
		strings.Join([]string{
			"You allowed an application to " + what + " documents.",
			"",
			"Application:  " + strconv.Quote(name),
			"Published by: " + publisher,
			"Organization: " + strconv.Quote(org.Name),
			"Databases:    " + which,
			"Address:      " + clientIP(ctx),
			"",
			"If this was not you, disconnect it under Account, Connected applications, and change your password.",
		}, "\n"))
}
