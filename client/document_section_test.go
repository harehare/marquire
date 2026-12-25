package client

import "testing"

func TestCutSection(t *testing.T) {
	const md = "---\n# Steps\n---\n\n# Deploy\n\nintro\n\n```sh\n## Steps\nls\n```\n\n> ## Steps\n\n## Steps\n\nfirst\n\n### Deep\n\n| a |\n| --- |\n| 1 |\n\n## Steps\n\n## Last\n\nend\n"

	blocks := []sectionBlock{
		{"yaml", "# Steps", 0, 1, 2, "::yaml:1"},
		{"heading", "Deploy", 1, 3, 20, "deploy"},
		{"code", "## Steps\nls", 0, 4, 5, "deploy::code:1"},
		{"blockquote", "## Steps", 0, 6, 7, "deploy::blockquote:1"},
		{"heading", "Steps", 2, 8, 13, "deploy/steps"},
		{"heading", "Deep", 3, 10, 12, "deploy/steps/deep"},
		{"heading", "Steps", 2, 14, 15, "deploy/steps-2"},
		{"heading", "Last", 2, 16, 19, "deploy/last"},
	}

	for section, want := range map[string]string{
		"deploy/steps":      "## Steps\n\nfirst\n\n### Deep\n\n| a |\n| --- |\n| 1 |\n",
		"deploy/steps/deep": "### Deep\n\n| a |\n| --- |\n| 1 |\n",
		"deploy/steps-2":    "## Steps\n",
		"deploy/last":       "## Last\n\nend\n",
		"deploy":            md[len("---\n# Steps\n---\n\n"):],
	} {
		if got, ok := cutSection(md, blocks, section); !ok || got != want {
			t.Errorf("%s: %q %v, want %q", section, got, ok, want)
		}
	}

	if got, ok := cutSection(md, blocks, "nope"); ok {
		t.Errorf("a section that is not there: %q", got)
	}

	if got, ok := cutSection("# Else\n", blocks, "deploy"); ok {
		t.Errorf("a document that changed: %q", got)
	}
}
