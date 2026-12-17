-- JSON of the limits an operator set for this organization alone (package plan, Override); empty for none.
ALTER TABLE orgs ADD COLUMN limit_overrides TEXT NOT NULL DEFAULT '';
