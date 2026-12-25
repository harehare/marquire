package gateway

import (
	"context"
	"strings"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

const (
	// maxLoggedRunes is how much of a search is kept: words, not a pasted page.
	maxLoggedRunes = 200
	// maxPendingSearches bounds what is held between two writes, over all databases.
	maxPendingSearches = 10_000
)

type searchKey struct {
	db    ids.DatabaseID
	day   string
	words string
}

// recordSearch notes what was searched for and whether anything was found, for a database that
// asks to keep it. It never notes who searched. Case and spacing do not make another search.
func (g *Gateway) recordSearch(orgID ids.OrgID, dbID ids.DatabaseID, words string, found bool) {
	words = strings.ToLower(strings.Join(strings.Fields(words), " "))
	if rs := []rune(words); len(rs) > maxLoggedRunes {
		words = string(rs[:maxLoggedRunes])
	}

	row := store.SearchRow{OrgID: orgID, DatabaseID: dbID, Day: dayOf(g.Now()), Words: words, Searches: 1}
	if !found {
		row.Empty = 1
	}

	g.meter.mu.Lock()
	defer g.meter.mu.Unlock()

	g.meter.addSearch(row)
}

// addSearch needs m.mu.
func (m *meter) addSearch(r store.SearchRow) {
	k := searchKey{r.DatabaseID, r.Day, r.Words}
	if cur := m.searches[k]; cur != nil {
		cur.Searches += r.Searches
		cur.Empty += r.Empty

		return
	}

	if len(m.searches) < maxPendingSearches {
		m.searches[k] = &r
	}
}

// flushSearches writes the searches seen. A failure keeps them for the next try.
func (g *Gateway) flushSearches(ctx context.Context) error {
	g.meter.mu.Lock()
	rows := make([]store.SearchRow, 0, len(g.meter.searches))

	for _, r := range g.meter.searches {
		rows = append(rows, *r)
	}
	g.meter.searches = map[searchKey]*store.SearchRow{}
	g.meter.mu.Unlock()

	if len(rows) == 0 {
		return nil
	}

	err := g.Store.AddSearches(ctx, rows)
	if err != nil {
		g.meter.mu.Lock()
		defer g.meter.mu.Unlock()

		for _, r := range rows {
			g.meter.addSearch(r)
		}
	}

	return err
}
