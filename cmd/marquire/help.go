package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/harehare/marquire/client"
)

// command is one entry of the help: a command, or one of those under it.
type command struct {
	name, args, about string
	// flags runs the command as far as its flags, for their help.
	flags func([]string) error
	// more describes the flags of a command that cannot be run that far without the service.
	more string
	subs []command
}

type commandGroup struct {
	title    string
	commands []command
}

func dbFlags(name string) func([]string) error {
	return func(args []string) error {
		return dbCommands[name](context.Background(), nil, append([]string{name}, args...))
	}
}

func under(run func([]string) error, name string) func([]string) error {
	return func(args []string) error { return run(append([]string{name}, args...)) }
}

// commandGroups is the one list of commands: the overview, each command's help and the guesses at
// a mistyped name all come from it. It is a function because the commands refer back to it.
func commandGroups() []commandGroup {
	return []commandGroup{
		{"Account", []command{
			{name: "signup", args: "-url <url> -email <you>", about: "create an account", flags: named(authCmd, "signup")},
			{name: "login", args: "-url <url> -email <you>", about: "sign in and save a token", flags: named(authCmd, "login")},
			{name: "logout", about: "end the saved session and forget it"},
			{name: "whoami", about: "show the signed-in user and organization"},
			{name: "verify", args: "<token> | -resend", about: "confirm your email address", flags: verifyCmd},
			{name: "password", about: "change a password, or reset a forgotten one", subs: []command{
				{name: "change", about: "set a new one, knowing the old"},
				{name: "reset", args: "-email <you> | -token <token>", about: "ask for a token by mail, then use it", flags: under(passwordCmd, "reset")},
			}},
			{name: "mfa", about: "the second factor of your account", subs: []command{
				{name: "enable", about: "add an authenticator app"}, {name: "disable", about: "turn it off"}, {name: "recovery-codes", about: "make new recovery codes"},
			}},
			{name: "session", about: "where you are signed in", subs: []command{
				{name: "ls", about: "list the sessions"}, {name: "rm", args: "<id>", about: "end one"}, {name: "rm-others", about: "end all but this one"},
			}},
		}},
		{"Databases", []command{
			{name: "db", about: "create, branch, inspect and delete databases", subs: []command{
				{name: "ls", about: "list the databases and branches"},
				{name: "create", args: "<name>", about: "make a database", flags: dbFlags("create")},
				{name: "access", args: "<db> [<email|user-id> none|read|write|default]", about: "show what each member may do with a database, or set it for one"},
				{name: "rm", args: "[-purge] <db>", about: "delete a database; it can be brought back for a while", more: "  -purge  remove it at once, for good"},
				{name: "deleted", about: "list what can still be brought back"},
				{name: "undelete", args: "<id|name> [new name]", about: "bring a deleted database back"},
				{name: "purge", args: "<id|name>", about: "remove a deleted database for good"},
				{name: "queries", args: "<db>", about: "list the saved queries: yours, and those shared with you"},
				{name: "wake", args: "<db>", about: "start a database that is scaled to zero", flags: dbFlags("wake")},
				{name: "compact", args: "<db>", about: "reclaim dead space; it is stopped meanwhile"},
				{name: "branch", args: "<db> <name>", about: "make a copy to try changes on, which deletes itself", flags: dbFlags("branch")},
				{name: "diff", args: "<before> <after>", about: "show which documents differ between two databases", flags: dbFlags("diff")},
				{name: "merge", args: "<branch>", about: "publish a branch on the database it was made from", flags: dbFlags("merge")},
				{name: "reset", args: "<branch>", about: "throw a branch's changes away", flags: dbFlags("reset")},
				{name: "revert", args: "<branch>", about: "undo the branch's newest merge"},
				{name: "detach", args: "<branch>", about: "make a branch a database of its own"},
				{name: "review", args: "ls | request | show | approve | close", about: "have a branch looked at before it is merged",
					more: "  ls                              the open reviews\n  request <branch> [-title t]     ask for one\n  show <branch> [-p]              what it would change; -p shows each document\n  approve <branch> -revision n    approve what show printed\n  close <branch>                  withdraw it"},
				{name: "protect", args: "<db>", about: "refuse direct writes and deletion"},
				{name: "unprotect", args: "<db>", about: "allow them again"},
				{name: "require-review", args: "<db>", about: "merge only what was approved", flags: dbFlags("require-review")},
				{name: "no-require-review", args: "<db>", about: "merge without approval"},
				{name: "checks", args: "<db> [-run] | <db> add|rm <check|saved query>", about: "find broken links and the like; fails if something is found",
					more: "  (nothing)           what each check found last\n  -run                run them all now; on a branch, for the branch\n  add <check>         broken-links, unlinked, no-heading, no-tags, or a saved query that is shared\n  -every day|week|manual  with add: how often it runs by itself (default day)\n  rm <check>          remove one"},
				{name: "insights", args: "<db>", about: "show the statements that cost the most", flags: dbFlags("insights")},
				{name: "searches", args: "<db>", about: "show what was searched for", flags: dbFlags("searches")},
				{name: "search-log", args: "<db> on|off", about: "keep what is searched for; off deletes it"},
				{name: "semantic-search", args: "<db> on|off", about: "search by meaning as well as by word"},
				{name: "document-history", args: "<db> on|off", about: "keep earlier versions of the documents"},
				{name: "metrics", args: "<db>", about: "show memory, CPU and size over time", flags: dbFlags("metrics")},
				{name: "rotate-key", args: "<db>", about: "replace the database's internal key", flags: dbFlags("rotate-key")},
			}},
			{name: "query", args: `<db> "SELECT ..." | -f <file> | -saved <name>`, about: "run SQL", flags: queryCmd},
			{name: "search", args: `<db> "words"`, about: "full-text search, best match first; -all \"words\" searches every database", flags: searchCmd},
			{name: "backup", about: "back up and restore databases", subs: []command{
				{name: "ls", args: "<db>", about: "list the backups"}, {name: "create", args: "<db>", about: "back up now"},
				{name: "restore", args: "<db> <backup-id> <new-name>", about: "make a new database from a backup"},
				{name: "download", args: "<db> <backup-id>", about: "save a backup as a file", more: "  -o file.tar.gz  write to this file (default backup-<id>.tar.gz)"},
				{name: "rm", args: "<db> <backup-id>", about: "delete a backup"},
				{name: "policy", args: "<db> [-every 24h -keep 7 | -off]", about: "show or set when backups are made by themselves",
					more: "  -every duration  back up this often (1h to 720h)\n  -keep n          how many scheduled backups to keep\n  -off             stop backing up by itself"},
			}},
			{name: "op", about: "what the service is doing to your databases", subs: []command{
				{name: "ls", args: "[db]", about: "list the operations", flags: under(opCmd, "ls")}, {name: "cancel", args: "<operation-id>", about: "cancel one"},
			}},
		}},
		{"Documents", []command{
			{name: "docs", args: "<db> [prefix]", about: "list documents", flags: docsCmd},
			{name: "upload", args: "<db> <dir|file>...", about: "upload Markdown files", flags: uploadCmd},
			{name: "import", args: "<db> <archive>", about: "import a .zip or .tar.gz of Markdown", flags: importCmd},
			{name: "history", args: "<db> <path>", about: "list, show or compare the versions kept of a document", flags: historyCmd},
			{name: "restore-doc", args: "<db> <path>", about: "put an earlier version, or a deleted document, back", flags: restoreDocCmd},
			{name: "rm-doc", args: "<db> <path>", about: "delete a document"},
		}},
		{"Organization", []command{
			{name: "org", about: "the organizations you belong to", subs: []command{{name: "ls", about: "list them"}, {name: "create", args: "<name>", about: "make one"},
				{name: "rename", args: "<new-name>", about: "rename the one you work in"}, {name: "delete", args: "<name>", about: "delete the one you work in, once it has no databases"}}},
			{name: "member", about: "who is in the organization", subs: []command{{name: "ls", about: "list the members"}, {name: "role", args: "<email|user-id> member|admin|owner", about: "change what one may do"}, {name: "rm", args: "<email|user-id>", about: "remove one"},
				{name: "access", args: "[none|read|write]", about: "show or set what members may do with databases they have no access of their own to"}}},
			{name: "invite", about: "invite people", subs: []command{
				{name: "create", args: "<email>", about: "send an invitation", more: "  -role role  member (default), admin or owner"}, {name: "ls", about: "list the open ones"},
				{name: "rm", args: "<id>", about: "withdraw one"}, {name: "accept", args: "<token>", about: "join, with the token you were mailed"},
			}},
			{name: "token", about: "API tokens", subs: []command{
				{name: "ls", about: "list the tokens"}, {name: "create", args: "-name <name>", about: "make one; its secret is shown once", flags: under(tokenCmd, "create")}, {name: "rm", args: "<id>", about: "revoke one"},
			}},
			{name: "ci", about: "let GitHub Actions workflows in without a stored secret", subs: []command{
				{name: "ls", about: "list the trusted repositories"}, {name: "add", args: "<owner/repo> -db a[,b]", about: "trust one", flags: under(ciCmd, "add")},
				{name: "rm", args: "<id>", about: "stop trusting one"}, {name: "token", about: "print a token, inside a workflow"},
			}},
			{name: "usage", about: "this month's usage", flags: usageCmd},
			{name: "activity", about: "the audit log, newest first", flags: activityCmd},
			{name: "webhook", about: "send events to an address of yours", subs: []command{
				{name: "ls", about: "list the webhooks"},
				{name: "create", args: "<https-url>", about: "add one; its secret is shown once", more: "  -events a,b  operation.succeeded, operation.failed, member.joined, review.requested, review.approved, alert.opened, alert.resolved, or * (default)\n  -desc text   a note"},
				{name: "test", args: "<id>", about: "send a test event"}, {name: "log", args: "<id>", about: "show what was sent"},
				{name: "pause", args: "<id>", about: "stop sending"}, {name: "resume", args: "<id>", about: "send again"}, {name: "rm", args: "<id>", about: "delete one"},
			}},
			{name: "maintenance", about: "when scheduled work may run (UTC)", subs: []command{
				{name: "show", about: "show the window"}, {name: "set", args: "<days> <HH:MM>", about: "set it: sat,sun 03:00", flags: under(maintenanceCmd, "set")}, {name: "clear", about: "remove it"},
			}},
			{name: "ip-allowlist", about: "where the organization's tokens work from", subs: []command{
				{name: "show", about: "show the addresses"}, {name: "set", args: "<cidr>...", about: "replace them"}, {name: "clear", about: "allow any address"},
			}},
			{name: "sso", about: "the organization's own OpenID Connect provider", subs: []command{
				{name: "show", about: "show it"},
				{name: "set", args: "<issuer> -client-id <id>", about: "set it; the secret is prompted for, or MARQUIRE_SSO_CLIENT_SECRET", more: "  -keep-secret  keep the stored client secret (the issuer must not change)"},
				{name: "require", about: "members must sign in with it"}, {name: "unrequire", about: "let them use a password again"},
				{name: "unlink", about: "separate your account from it"}, {name: "rm", about: "remove it"},
			}},
		}},
		{"Running the service", []command{
			{name: "serve", about: "run the service"},
			{name: "agent", about: "run mq-db on a host, for a service elsewhere"},
			{name: "pki", about: "make the certificates for mutual TLS with agents"},
			{name: "audit", about: "verify the audit log's hash chain, or anchor its head"},
			{name: "operator", about: "grant and revoke platform administrators, move databases; on the server"},
			{name: "pepper", about: "re-encrypt stored secrets after rotating MARQUIRE_TOKEN_PEPPER"},
			{name: "probe", about: "create, query and delete a database, and report timings"},
			{name: "loadtest", about: "drive a service with many users, and report throughput"},
			{name: "healthcheck", about: "probe /healthz, for a container's health check"},
			{name: "mailbox", about: "print the newest mails the file mailer wrote"},
			{name: "version", about: "print the version"},
		}},
	}
}

func named(run func(string, []string) error, name string) func([]string) error {
	return func(args []string) error { return run(name, args) }
}

// isService says whether a command is one that runs the service, whose own flag set has its help.
func isService(name string) bool {
	groups := commandGroups()

	return slices.ContainsFunc(groups[len(groups)-1].commands, func(c command) bool { return c.name == name })
}

func findCommand(list []command, name string) (command, bool) {
	i := slices.IndexFunc(list, func(c command) bool { return c.name == name })
	if i < 0 {
		return command{}, false
	}

	return list[i], true
}

func allCommands() (all []command) {
	for _, g := range commandGroups() {
		all = append(all, g.commands...)
	}

	return all
}

func isHelp(a string) bool { return a == "-h" || a == "-help" || a == "--help" }

// helpOnly is set while a command runs only for the help of its flags.
var helpOnly bool

// flagsRefused is set once the flag package has said what is wrong with the flags.
var flagsRefused bool

func printList(w io.Writer, list []command) {
	room := 0
	for _, c := range list {
		room = max(room, len(c.name))
	}

	for _, c := range list {
		fmt.Fprintf(w, "  %-*s  %s\n", room, c.name, c.about)
	}
}

func printOverview(w io.Writer) {
	fmt.Fprintln(w, "usage: marquire <command> [flags]")

	for _, g := range commandGroups() {
		fmt.Fprintf(w, "\n%s\n", g.title)
		printList(w, g.commands)
	}
	fmt.Fprintln(w, `
marquire help <command> tells more about one. <db> is a database's name or ID.
--json prints a list as JSON. MARQUIRE_URL and MARQUIRE_TOKEN stand in for the saved sign-in.`)
}

func usageLine(path string, c command) string {
	args := c.args
	if len(c.subs) > 0 {
		args = "<command>"
	}

	if c.flags != nil {
		args = strings.TrimSpace(args + " [flags]")
	}

	return strings.TrimSpace("usage: marquire " + path + " " + args)
}

func printCommand(w io.Writer, path string, c command) {
	fmt.Fprintf(w, "%s\n\n%s\n", usageLine(path, c), strings.ToUpper(c.about[:1])+c.about[1:]+".")

	if len(c.subs) > 0 {
		fmt.Fprintln(w)
		printList(w, c.subs)
		fmt.Fprintf(w, "\nmarquire help %s <command> tells more about one.\n", path)
	}

	if c.more != "" {
		fmt.Fprintf(w, "\n%s\n", c.more)
	}

	if c.flags != nil {
		fmt.Fprintln(w)
		helpOnly = true
		_ = c.flags([]string{"-h"})
		helpOnly = false
	}
}

// helpCmd is `marquire help [command [command]]`.
func helpCmd(args []string) error {
	if len(args) == 0 {
		printOverview(os.Stdout)
		return nil
	}

	c, ok := findCommand(allCommands(), args[0])
	if !ok {
		return unknown("", args[0], allCommands())
	}

	if isService(c.name) {
		fmt.Printf("marquire %s: %s.\nmarquire %s -h lists its flags.\n", c.name, c.about, c.name)
		return nil
	}

	if len(args) > 1 && len(c.subs) > 0 {
		sub, ok := findCommand(c.subs, args[1])
		if !ok {
			return unknown(c.name+" ", args[1], c.subs)
		}
		printCommand(os.Stdout, c.name+" "+sub.name, sub)

		return nil
	}
	printCommand(os.Stdout, c.name, c)

	return nil
}

// misuse is an error in how a command was called.
type misuse struct{ msg string }

func (m misuse) Error() string { return m.msg }

// otherWords are what people try for a command that has another name here.
var otherWords = map[string][]string{"list": {"ls"}, "show": {"ls"}, "delete": {"rm", "rm-doc"}, "remove": {"rm"}, "new": {"create"}, "add": {"create"}, "sql": {"query"}, "documents": {"docs"}, "restore": {"backup", "undelete", "restore-doc"}}

func unknown(path, name string, list []command) error {
	msg := fmt.Sprintf("there is no command %q", path+name)

	for _, c := range list {
		if slices.Contains(otherWords[name], c.name) || distance(name, c.name) <= max(1, len(c.name)/3) {
			msg += fmt.Sprintf("; did you mean marquire %s%s?", path, c.name)
			break
		}
	}

	return misuse{msg + "\n  " + strings.TrimSpace("marquire help "+path) + " lists them"}
}

// distance is how many letters have to change to make a of b.
func distance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}

	for i := range len(a) {
		diagonal := row[0]
		row[0] = i + 1

		for j := range len(b) {
			cost := 1
			if a[i] == b[j] {
				cost = 0
			}
			diagonal, row[j+1] = row[j+1], min(row[j+1]+1, row[j]+1, diagonal+cost)
		}
	}

	return row[len(b)]
}

// checkCall answers what needs no service: a request for help, a group without a command, and a
// name that is not one. handled means there is nothing left to run.
func checkCall(cmd string, args []string) (handled bool, err error) {
	c, ok := findCommand(allCommands(), cmd)
	if !ok {
		return true, unknown("", cmd, allCommands())
	}

	if isService(cmd) {
		return false, nil
	}

	if i := slices.IndexFunc(args, isHelp); i >= 0 && (i == 0 || args[i-1] != "-p") && !slices.Contains(args[:i], "--") {
		return true, helpCmd(append([]string{cmd}, args[:min(i, 1)]...))
	}

	if len(c.subs) == 0 {
		return false, nil
	}

	if len(args) == 0 {
		printCommand(os.Stderr, cmd, c)
		return true, misuse{}
	}

	if _, ok := findCommand(c.subs, args[0]); !ok {
		return true, unknown(cmd+" ", args[0], c.subs)
	}

	return false, nil
}

// fail reports err and returns the exit code: 2 for a command called wrongly, 1 for one that failed.
func fail(cmd string, args []string, err error) int {
	path := cmd
	c, known := findCommand(allCommands(), cmd)

	if known && len(c.subs) > 0 && len(args) > 0 {
		if sub, ok := findCommand(c.subs, args[0]); ok {
			c, path = sub, cmd+" "+sub.name
		}
	}

	if m, ok := err.(misuse); ok {
		if m.msg != "" {
			fmt.Fprintln(os.Stderr, "marquire:", cleanLines(m.msg))
		}

		return 2
	}

	if known && !isService(cmd) && (flagsRefused || strings.HasPrefix(err.Error(), "usage: ")) {
		fmt.Fprintf(os.Stderr, "%s\n  marquire help %s tells more\n", usageLine(path, c), path)
		return 2
	}

	if strings.HasPrefix(err.Error(), "usage: ") {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	fmt.Fprintln(os.Stderr, "marquire:", cleanLines(describe(err)))

	return 1
}

func printFlags(fs *flag.FlagSet) {
	fmt.Println("Flags:")
	t := newTable("")

	fs.VisitAll(func(f *flag.Flag) {
		kind, text := flag.UnquoteUsage(f)
		if f.DefValue != "" && f.DefValue != "0" && f.DefValue != "0s" && f.DefValue != "false" && f.DefValue != "-1" && !strings.Contains(text, "default") {
			text += " (default " + f.DefValue + ")"
		}
		fprintf(t, "  %s\t%s\n", strings.TrimSpace("-"+f.Name+" "+kind), text)
	})
	_ = t.Flush()
}

// helpClient stands in for the service while a command runs only for its flags.
func helpClient() *client.Client { return client.New("", "") }
