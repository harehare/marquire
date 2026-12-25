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

const mfaUsage = "usage: marquire mfa enable | disable | recovery-codes"

// mfaCmd manages the second factor of the signed-in account.
func mfaCmd(args []string) error {
	if len(args) != 1 {
		return errors.New(mfaUsage)
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(5 * time.Minute)
	defer cancel()

	switch args[0] {
	case "enable":
		s, err := c.SetupTOTP(ctx)
		if err != nil {
			return err
		}
		fprintf(os.Stderr, "add this to your authenticator app:\n")
		printf("secret %s\nuri    %s\n", s.Secret, s.URI)

		code, err := readSecret("Code from the app: ", "MARQUIRE_MFA_CODE")
		if err != nil {
			return err
		}

		return showCodes(c.ConfirmTOTP(ctx, strings.TrimSpace(code)))
	case "disable":
		pw, err := readPassword("Password: ")
		if err != nil {
			return err
		}

		code, err := readSecret("Code from the app, or a recovery code: ", "MARQUIRE_MFA_CODE")
		if err != nil {
			return err
		}

		return done(c.DisableTOTP(ctx, pw, strings.TrimSpace(code)), "MFA is off")
	case "recovery-codes":
		code, err := readSecret("Code from the app: ", "MARQUIRE_MFA_CODE")
		if err != nil {
			return err
		}

		return showCodes(c.RegenerateRecoveryCodes(ctx, strings.TrimSpace(code)))
	}

	return errors.New(mfaUsage)
}

func showCodes(codes []string, err error) error {
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "recovery codes, shown only this once: keep them somewhere safe")

	for _, c := range codes {
		say(c)
	}

	return nil
}

const allowlistUsage = "usage: marquire ip-allowlist show | set <cidr>... | clear"

// allowlistCmd manages where the organization's tokens may be used from.
func allowlistCmd(args []string) error {
	if len(args) == 0 || (args[0] == "set") != (len(args) > 1) {
		return errors.New(allowlistUsage)
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(30 * time.Second)
	defer cancel()

	id, err := orgID(ctx, c)
	if err != nil {
		return err
	}
	var l client.IPAllowlist

	switch args[0] {
	case "show":
		l, err = c.GetIPAllowlist(ctx, id)
	case "set":
		l, err = c.SetIPAllowlist(ctx, id, args[1:])
	case "clear":
		l, err = c.SetIPAllowlist(ctx, id, nil)
	default:
		return errors.New(allowlistUsage)
	}

	if err != nil {
		return err
	}

	if asJSON {
		return writeJSON(l)
	}

	if len(l.CIDRs) == 0 {
		say("any address is allowed")
	}

	for _, x := range l.CIDRs {
		say(x)
	}
	fprintf(os.Stderr, "your address: %s\n", l.YourIP)

	return nil
}

// dbRotateKey replaces a database's internal key.
func dbRotateKey(ctx context.Context, c *client.Client, args []string) error {
	fs := newFlags("db rotate-key")
	revoke := fs.Bool("revoke-previous", false, "end the old key as soon as the switch is done, for one that has leaked")

	if err := fs.Parse(reorder(args[1:])); err != nil || fs.NArg() != 1 {
		return errors.New("usage: marquire db rotate-key <db> [-revoke-previous]")
	}

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	if err := c.RotateKey(ctx, d.ID, *revoke); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "rotation started; your tokens stay as they are")

	return nil
}
