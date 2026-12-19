-- cow_of is the database whose store a copy-on-write branch reads its shared pages from ('' for
-- an instance that is not one). Until the branch is made standalone, the database it names must
-- not be compacted, upgraded or deleted: its pages are replaced or gone.
ALTER TABLE instances ADD COLUMN cow_of TEXT NOT NULL DEFAULT '';
