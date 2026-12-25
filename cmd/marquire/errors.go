package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/harehare/marquire/client"
)

const problemPrefix = "urn:marquire:problem:"

// hints say what to do about a kind of problem.
var hints = map[string]string{
	"unauthorized":       "sign in again: marquire login -url <url> -email <you>",
	"email-not-verified": "marquire verify <token from the mail>, or marquire verify -resend",
	"mfa-required":       "add the code from your app: -mfa 123456",
	"quota-exceeded":     "marquire usage shows what is used",
	"database-protected": "change a branch and merge it: marquire help db branch",
	"org-mfa-required":   "turn it on: marquire mfa enable",
}

// describe is what a person reads for err: what went wrong, and what to do about it.
func describe(err error) string {
	var unreachable *url.Error
	var p *client.Error

	switch {
	case errors.As(err, &p):
		msg := p.Detail
		if msg == "" {
			msg = p.Title
		}

		if p.Status >= 500 || p.Detail == "" {
			msg += fmt.Sprintf(" (HTTP %d)", p.Status)
		}

		if p.RetryAfter > 0 {
			msg += fmt.Sprintf("; try again in %d s", p.RetryAfter)
		}
		hint := hints[strings.TrimPrefix(p.Type, problemPrefix)]

		if p.Status == 404 && strings.HasPrefix(p.Detail, "no database ") {
			hint = "marquire db ls lists the databases"
		}

		if hint != "" {
			msg += "\n  " + hint
		}

		return msg
	case errors.Is(err, context.DeadlineExceeded):
		return "the service did not answer in time"
	case errors.As(err, &unreachable):
		where := unreachable.URL
		if u, perr := url.Parse(where); perr == nil && u.Host != "" {
			where = u.Scheme + "://" + u.Host
		}

		return fmt.Sprintf("cannot reach %s: %v", where, unreachable.Err)
	}

	return err.Error()
}
