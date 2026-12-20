//go:build !windows

package desktop

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Resolved is what `desktop apps --resolve ID` prints: what to start for an
// application of the menu, or why it can't be started.
type Resolved struct {
	Name  string   `json:"name,omitempty"`
	Argv  []string `json:"argv,omitempty"`
	Dir   string   `json:"dir,omitempty"`
	Error string   `json:"error,omitempty"`
	// NotFound is set when the menu has no such application.
	NotFound bool `json:"not_found,omitempty"`
}

// AppsMain is `desktop apps [--search] [--query Q] [--limit N]`: print the
// applications this user can start as JSON. The agent runs it as the desktop
// user when no desktop is running. With --search the answer is a search (see
// api.DesktopAppsQuery) and nothing runs, since there is no desktop.
func AppsMain(args []string, stdout, stderr io.Writer) int {
	if geteuid() == 0 {
		fmt.Fprintln(stderr, ErrRoot)
		return 4
	}
	fs := flag.NewFlagSet("desktop apps", flag.ContinueOnError)
	fs.SetOutput(stderr)
	search := fs.Bool("search", false, "answer a search")
	query := fs.String("query", "", "the words to search for")
	limit := fs.Int("limit", 0, "the most applications to return")
	session := fs.Bool("session", false, "the menu of a desktop session of this machine: match OnlyShowIn against XDG_CURRENT_DESKTOP")
	resolve := fs.String("resolve", "", "print what to start for this application ID")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *session {
		// the menu of a session of another desktop: its names, from
		// XDG_CURRENT_DESKTOP, decide what is shown there
		if l := strings.Split(os.Getenv("XDG_CURRENT_DESKTOP"), ":"); len(l) > 0 && l[0] != "" && len(l) <= 8 {
			showIn = l
		}
	}
	home := os.Getenv("HOME")
	locales := Locales(os.Getenv("LC_ALL"), os.Getenv("LC_MESSAGES"), os.Getenv("LANGUAGE"), os.Getenv("LANG"))
	entries, _ := Scan(DataDirs(home, os.Getenv("XDG_DATA_HOME"), os.Getenv("XDG_DATA_DIRS")), locales, nil)
	if *resolve != "" {
		var r Resolved
		name, argv, dir, err := ResolveApp(entries, *resolve)
		switch {
		case err != nil:
			r.Error = err.Error()
			r.NotFound = strings.HasPrefix(err.Error(), "no application ")
		default:
			r.Name, r.Argv, r.Dir = name, argv, dir
		}
		if err := json.NewEncoder(stdout).Encode(r); err != nil {
			return 1
		}
		return 0
	}
	var out api.DesktopApps
	if *search {
		q := api.DesktopAppsQuery{Query: *query, Limit: *limit}
		if err := q.Validate(); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		found, total := Find(entries, q, nil)
		out = api.DesktopApps{Apps: []api.DesktopApp{}, Searched: true, Total: total}
		for _, f := range found {
			out.Apps = append(out.Apps, AppOf(f))
		}
	} else {
		out = api.DesktopApps{Apps: Apps(entries)}
	}
	if err := json.NewEncoder(stdout).Encode(out); err != nil {
		return 1
	}
	return 0
}
