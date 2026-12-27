package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/harehare/marquire/client"
)

// dbInsights shows the statements that cost the most.
func dbInsights(ctx context.Context, c *client.Client, args []string) error {
	fs := newFlags("db insights")
	sortBy := fs.String("sort", "total_time", "total_time, count, max_time, errors or bytes_out")
	days := fs.Int("days", 7, "how many days back, up to 30")
	n := fs.Int("n", 20, "how many statements")

	if err := fs.Parse(reorder(args[1:], "sort", "days", "n")); err != nil || fs.NArg() != 1 {
		return errors.New("usage: marquire db insights <db> [-sort total_time|count|max_time|errors|bytes_out] [-days 7] [-n 20]")
	}

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	today := time.Now().UTC()
	items, err := c.Insights(ctx, d.ID, client.InsightOptions{
		From: today.AddDate(0, 0, -(max(*days, 1) - 1)).Format("2006-01-02"), To: today.Format("2006-01-02"), Sort: *sortBy, Limit: *n})
	if err != nil {
		return err
	}

	if asJSON {
		return writeJSON(items)
	}
	w := newTable("no statements in these days")
	fmt.Fprintln(w, "QUERIES\tERRORS\tTOTAL\tAVG\tMAX\tSTATEMENT")

	for _, x := range items {
		fprintf(w, "%d\t%d\t%s\t%s\t%s\t%s\n", x.Queries, x.Errors, ms(x.TotalMS), ms(int64(x.AvgMS)), ms(x.MaxMS), x.Shape)
	}

	return w.Flush()
}

// dbSearches shows what was searched for.
func dbSearches(ctx context.Context, c *client.Client, args []string) error {
	fs := newFlags("db searches")
	empty := fs.Bool("empty", false, "only searches that found nothing")
	days := fs.Int("days", 7, "how many days back, up to 30")
	n := fs.Int("n", 20, "how many searches")

	if err := fs.Parse(reorder(args[1:], "days", "n")); err != nil || fs.NArg() != 1 {
		return errors.New("usage: marquire db searches <db> [-empty] [-days 7] [-n 20]")
	}

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	today := time.Now().UTC()

	items, enabled, err := c.Searches(ctx, d.ID, client.SearchOptions{
		From: today.AddDate(0, 0, -(max(*days, 1) - 1)).Format("2006-01-02"), To: today.Format("2006-01-02"), Empty: *empty, Limit: *n})
	if err != nil {
		return err
	}

	if !enabled {
		return fmt.Errorf("%s does not keep its searches: turn it on with marquire db search-log %s on", d.Name, d.Name)
	}

	if asJSON {
		return writeJSON(items)
	}
	w := newTable("no searches in these days")
	fmt.Fprintln(w, "SEARCHES\tFOUND NOTHING\tQUERY")

	for _, x := range items {
		fprintf(w, "%d\t%d\t%s\n", x.Searches, x.Empty, x.Query)
	}

	return w.Flush()
}

// dbSwitch turns the search log, semantic search or the history of documents on or off.
func dbSwitch(ctx context.Context, c *client.Client, args []string) error {
	if len(args) != 3 || (args[2] != "on" && args[2] != "off") {
		return fmt.Errorf("usage: marquire db %s <db> on|off", args[0])
	}

	d, err := c.FindDatabase(ctx, args[1])
	if err != nil {
		return err
	}
	on := args[2] == "on"

	cfg := &client.DatabaseConfig{SearchLog: &on}

	switch args[0] {
	case "semantic-search":
		cfg = &client.DatabaseConfig{SemanticSearch: &on}
	case "document-history":
		cfg = &client.DatabaseConfig{DocumentHistory: &on}
	}

	_, err = c.UpdateDatabase(ctx, d.ID, client.DatabasePatch{Config: cfg})

	return done(err, "%s is %s for %s", args[0], args[2], d.Name)
}

// dbMetrics shows the readings over time.
func dbMetrics(ctx context.Context, c *client.Client, args []string) error {
	fs := newFlags("db metrics")
	rng := fs.String("range", "24h", "1h, 24h or 7d")

	if err := fs.Parse(reorder(args[1:], "range")); err != nil || fs.NArg() != 1 {
		return errors.New("usage: marquire db metrics <db> [-range 1h|24h|7d]")
	}

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	m, err := c.Metrics(ctx, d.ID, *rng)
	if err != nil {
		return err
	}

	if len(m.Points) == 0 {
		fmt.Println("no readings in this range (the database was stopped, or has not been running for a minute)")
		return nil
	}

	if asJSON {
		return writeJSON(m)
	}
	w := newTable("")
	fmt.Fprintln(w, "TIME\tCPU\tMEMORY\tSTORE\tDOCUMENTS")

	for _, p := range m.Points {
		cpu, mem := "-", "-"
		if p.CPUCores != nil {
			cpu = fmt.Sprintf("%.2f", *p.CPUCores)
		}

		if p.MemoryBytes != nil {
			mem = humanBytes(*p.MemoryBytes)
		}
		fprintf(w, "%s\t%s\t%s\t%s\t%d\n", p.Time.Local().Format("01-02 15:04"), cpu, mem, humanBytes(p.StoreBytes), p.Documents)
	}

	if err := w.Flush(); err != nil {
		return err
	}

	if m.MemoryLimitBytes > 0 || m.CPULimit > 0 {
		printf("limits: %.2f cores, %s memory\n", m.CPULimit, humanBytes(m.MemoryLimitBytes))
	}

	return nil
}
