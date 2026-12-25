package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/harehare/marquire/client"
)

func authCmd(name string, args []string) error {
	fs := newFlags(name)
	cur := loadConfig()
	url := fs.String("url", cur.URL, "service URL (saved for next time)")
	email := fs.String("email", "", "email address")
	mfa := fs.String("mfa", "", "TOTP or recovery code (login, when MFA is on)")

	org := fs.String("org", "", "organization name (signup) or ID (login)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *url == "" || *email == "" {
		return errors.New("-url and -email are required")
	}

	pw, err := readPassword("Password: ")
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(30 * time.Second)
	defer cancel()
	c := newClient(*url, "")

	var res client.AuthResult
	if name == "signup" {
		res, err = c.Signup(ctx, *email, pw, *org)
	} else {
		res, err = c.Login(ctx, *email, pw, *mfa, *org)
	}

	if err != nil {
		return err
	}

	if err := saveConfig(cliConfig{URL: *url, Token: res.Secret()}); err != nil {
		return err
	}
	printf("signed in as %s (organization %s)\n", res.User.Email, res.Org.Name)

	if name == "signup" && !res.User.EmailVerified {
		fmt.Println("check your mail, then run marquire verify <token>: databases cannot be created until the address is verified")
	}

	return nil
}

// verifyCmd confirms an email address with the mailed token, or asks for the mail again.
func verifyCmd(args []string) error {
	fs := newFlags("verify")
	url := fs.String("url", loadConfig().URL, "service URL")
	resend := fs.Bool("resend", false, "send the mail again (signed in)")

	var token string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		token, args = args[0], args[1:]
	}

	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(30 * time.Second)
	defer cancel()

	if *resend {
		c, err := api()
		if err != nil {
			return err
		}

		if err := c.ResendVerification(ctx); err != nil {
			return err
		}
		fmt.Println("sent again")

		return nil
	}

	if *url == "" || token == "" {
		return errors.New("give the token from the mail (and -url when not signed in), or -resend")
	}

	if err := newClient(*url, "").VerifyEmail(ctx, token); err != nil {
		var p *client.Error
		if errors.As(err, &p) && p.Status == 400 {
			return errors.New("that token is wrong, used or expired; marquire verify -resend sends a new one")
		}

		return err
	}
	fmt.Println("email address confirmed")

	return nil
}

// logout ends the saved session on the server, if it is one (a token made with `token create`
// is not), and forgets it here. A service that cannot be reached does not stop the log out.
func logout() error {
	cfg := loadConfig()
	if cfg.URL != "" && cfg.Token != "" {
		ctx, cancel := ctxTimeout(10 * time.Second)
		defer cancel()

		cl := newClient(cfg.URL, cfg.Token)
		if ss, err := cl.ListSessions(ctx); err == nil {
			for _, s := range ss {
				if s.Current {
					_ = cl.RevokeSession(ctx, s.ID)
				}
			}
		}
	}
	cfg.Token = ""

	return done(saveConfig(cfg), "signed out")
}

func whoami() error {
	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(30 * time.Second)
	defer cancel()

	me, err := c.Me(ctx)
	if err != nil {
		return err
	}

	if asJSON {
		return writeJSON(me)
	}
	printf("%s  org %s (%s, %s)  mfa=%v\n", me.User.Email, me.Org.Name, me.Org.Plan, me.Role, me.MFAEnabled)

	return nil
}

func tokenCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: marquire token ls [-all] | create -name n -scope db:read[,db:write] [-days 30] [-db a,b] | rotate <id> | rm [-member] <id>")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	switch args[0] {
	case "ls":
		fs := newFlags("token ls")
		all := fs.Bool("all", false, "every member's tokens (needs org:admin)")

		if err := fs.Parse(args[1:]); err != nil {
			return err
		}

		if *all {
			return listOrgTokens(ctx, c)
		}

		ts, err := c.ListTokens(ctx)
		if err != nil {
			return err
		}
		if asJSON {
			return writeJSON(ts)
		}
		w := newTable("no tokens: marquire token create <name>")
		fmt.Fprintln(w, "NAME\tID\tPREFIX\tSCOPES\tEXPIRES\tFROM")

		for _, t := range ts {
			expires, from := tokenLimits(t)
			fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", t.Name, t.ID, t.Prefix, strings.Join(t.Scopes, ","), expires, from)
		}

		return w.Flush()
	case "create":
		fs := newFlags("token create")
		name := fs.String("name", "", "token name; may also come first, as in token create ci")
		scope := fs.String("scope", "db:read", "comma-separated: db:read, db:write, db:admin, org:admin")
		days := fs.Int("days", 0, "expire after this many days (0: never)")

		dbs := fs.String("db", "", "comma-separated databases (names or IDs) the token is limited to")
		from := fs.String("from", "", "comma-separated addresses or CIDR ranges the token may be used from, such as 203.0.113.0/24")
		rest, first := args[1:], ""
		if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
			first, rest = rest[0], rest[1:]
		}

		if err := fs.Parse(rest); err != nil {
			return err
		}

		if *name == "" {
			*name = first
		}

		if *name == "" {
			return errors.New("give the token a name: marquire token create <name>")
		}
		var ids []string

		for _, n := range strings.Split(*dbs, ",") {
			if n = strings.TrimSpace(n); n != "" {
				d, err := c.FindDatabase(ctx, n)
				if err != nil {
					return err
				}
				ids = append(ids, d.ID)
			}
		}

		var cidrs []string

		for _, a := range strings.Split(*from, ",") {
			if a = strings.TrimSpace(a); a != "" {
				cidrs = append(cidrs, a)
			}
		}

		t, err := c.CreateTokenWith(ctx, client.TokenOptions{Name: *name, Scopes: strings.Split(*scope, ","), ExpiresInDays: *days, DatabaseIDs: ids, AllowedCIDRs: cidrs})
		if err != nil {
			return err
		}
		say(t.Secret)
		fmt.Fprintln(os.Stderr, "this secret is shown only once")

		return nil
	case "rotate":
		if len(args) != 2 {
			return errors.New("usage: marquire token rotate <id>")
		}

		t, err := c.RotateToken(ctx, args[1])
		if err != nil {
			return err
		}
		say(t.Secret)
		fmt.Fprintln(os.Stderr, "this secret is shown only once; the old one no longer works")

		return nil
	case "rm":
		fs := newFlags("token rm")
		member := fs.Bool("member", false, "the token is another member's (needs org:admin)")

		if err := fs.Parse(args[1:]); err != nil {
			return err
		}

		if fs.NArg() != 1 {
			return errors.New("usage: marquire token rm [-member] <id>")
		}

		if !*member {
			return done(c.RevokeToken(ctx, fs.Arg(0)), "revoked")
		}

		me, err := c.Me(ctx)
		if err != nil {
			return err
		}

		return done(c.RevokeOrgToken(ctx, me.Org.ID, fs.Arg(0)), "revoked")
	}

	return fmt.Errorf("unknown token command %q", args[0])
}

// tokenLimits says when a token ends and where it may be used from.
func tokenLimits(t client.Token) (expires, from string) {
	expires, from = "never", "anywhere"
	if t.ExpiresAt != "" {
		expires = when(t.ExpiresAt)
	}

	if len(t.AllowedCIDRs) > 0 {
		from = strings.Join(t.AllowedCIDRs, ",")
	}

	return expires, from
}

func listOrgTokens(ctx context.Context, c *client.Client) error {
	me, err := c.Me(ctx)
	if err != nil {
		return err
	}

	ts, err := c.ListOrgTokens(ctx, me.Org.ID)
	if err != nil {
		return err
	}

	if asJSON {
		return writeJSON(ts)
	}
	w := newTable("no tokens")
	fmt.Fprintln(w, "MEMBER\tNAME\tID\tPREFIX\tSCOPES\tEXPIRES\tFROM")

	for _, t := range ts {
		expires, from := tokenLimits(t.Token)
		fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", t.Email, t.Token.Name, t.Token.ID, t.Token.Prefix, strings.Join(t.Token.Scopes, ","), expires, from)
	}

	return w.Flush()
}

func sessionCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: marquire session ls | rm <id> | rm-others")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	switch args[0] {
	case "ls":
		ss, err := c.ListSessions(ctx)
		if err != nil {
			return err
		}
		if asJSON {
			return writeJSON(ss)
		}
		w := newTable("no sessions: the token from signup is an API token (marquire token ls)")
		fmt.Fprintln(w, "ID\tCLIENT\tADDRESS\tSIGNED IN\tLAST USED\t")

		for _, s := range ss {
			mark := ""
			if s.Current {
				mark = "(this session)"
			}

			addr := s.LastUsedIP
			if addr == "" {
				addr = s.IP
			}
			fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.UserAgent, addr, when(s.CreatedAt), when(s.LastUsedAt), mark)
		}

		return w.Flush()
	case "rm":
		if len(args) != 2 {
			return errors.New("usage: marquire session rm <id>")
		}

		return done(c.RevokeSession(ctx, args[1]), "signed out")
	case "rm-others":
		n, err := c.RevokeOtherSessions(ctx)
		if err != nil {
			return err
		}
		printf("signed out %d session(s)\n", n)

		return nil
	}

	return fmt.Errorf("unknown session command %q", args[0])
}

func passwordCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: marquire password reset -url U -email E | reset -url U -token T [-mfa code] | change")
	}

	switch args[0] {
	case "reset":
		fs := newFlags("password reset")
		url := fs.String("url", loadConfig().URL, "service URL")
		email := fs.String("email", "", "ask for a reset token to be mailed to this address")
		token := fs.String("token", "", "the mailed token: set a new password with it")

		mfa := fs.String("mfa", "", "TOTP or recovery code, when the account has MFA")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}

		if *url == "" || (*email == "") == (*token == "") {
			return errors.New("give -url and exactly one of -email (ask for a token) or -token (use it)")
		}

		ctx, cancel := ctxTimeout(30 * time.Second)
		defer cancel()

		c := newClient(*url, "")
		if *email != "" {
			if err := c.RequestPasswordReset(ctx, *email); err != nil {
				return err
			}
			fmt.Println("if that address has an account, a reset token is on its way")

			return nil
		}

		pw, err := readSecret("New password: ", "MARQUIRE_NEW_PASSWORD")
		if err != nil {
			return err
		}

		if err := c.ConfirmPasswordReset(ctx, *token, pw, *mfa); err != nil {
			return err
		}
		fmt.Println("password changed; sign in again with `marquire login`")

		return nil
	case "change":
		c, err := api()
		if err != nil {
			return err
		}

		cur, err := readSecret("Current password: ", "MARQUIRE_PASSWORD")
		if err != nil {
			return err
		}

		pw, err := readSecret("New password: ", "MARQUIRE_NEW_PASSWORD")
		if err != nil {
			return err
		}

		ctx, cancel := ctxTimeout(30 * time.Second)
		defer cancel()

		if err := c.ChangePassword(ctx, cur, pw); err != nil {
			return err
		}
		fmt.Println("password changed; your other sessions were signed out")

		return nil
	}

	return fmt.Errorf("unknown password command %q", args[0])
}

// ssoCmd manages the organization's own sign-in provider. Linking an account to it needs a browser,
// so it is done on the console's Account page.
func ssoCmd(args []string) error {
	const usageText = "usage: marquire sso show | set <issuer> -client-id <id> [-keep-secret] | require | unrequire | unlink | rm"

	if len(args) == 0 {
		return errors.New(usageText)
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	org, err := orgID(ctx, c)
	if err != nil {
		return err
	}

	switch args[0] {
	case "show":
		s, err := c.GetOrgSSO(ctx, org)
		if err != nil {
			return err
		}

		if !s.Configured {
			fmt.Println("not configured")
		} else {
			printf("issuer    %s\nclient    %s\nrequired  %v\n", s.Issuer, s.ClientID, s.Required)
		}

		if s.CallbackURL != "" {
			printf("redirect  %s\nlogin     %s\n", s.CallbackURL, s.LoginURL)
		}

		return nil
	case "set":
		fs := newFlags("sso set")
		clientID := fs.String("client-id", "", "the client ID registered at the provider")
		keep := fs.Bool("keep-secret", false, "keep the stored client secret (the issuer must not change)")

		if err := fs.Parse(reorder(args[1:], "client-id")); err != nil {
			return err
		}

		if fs.NArg() != 1 || *clientID == "" {
			return errors.New("usage: marquire sso set <issuer> -client-id <id> [-keep-secret]; the secret is read from MARQUIRE_SSO_CLIENT_SECRET, a prompt, or stdin")
		}

		secret := ""
		if !*keep {
			if secret, err = readSecret("client secret: ", "MARQUIRE_SSO_CLIENT_SECRET"); err != nil {
				return err
			}
		}

		s, err := c.SetOrgSSO(ctx, org, fs.Arg(0), *clientID, secret)
		if err != nil {
			return err
		}

		if s.CallbackURL != "" {
			fprintf(os.Stderr, "register this redirect URI at the provider: %s\n", s.CallbackURL)
		}

		return done(nil, "saved")
	case "require", "unrequire":
		err := c.RequireSSO(ctx, org, args[0] == "require")
		if err == nil && args[0] == "require" {
			fmt.Fprintln(os.Stderr, "members and admins must now sign in with it; owners can still use a password")
		}

		return err
	case "unlink":
		return done(c.UnlinkSSO(ctx, org), "your account is no longer linked to it")
	case "rm":
		return done(c.DeleteOrgSSO(ctx, org), "removed")
	}

	return fmt.Errorf("unknown sso command %q; %s", args[0], usageText)
}
