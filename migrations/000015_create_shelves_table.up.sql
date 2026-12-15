-- Physical shelves: a user's named, ordered rows of books. A shelf is just
-- an ordered list — there is deliberately no width or height on it. You fill
-- a shelf until it looks full and then start the next one, so the app never
-- needs centimetres (decided with the user 2026-12-15).
CREATE TABLE shelves (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       text NOT NULL,
    position   integer NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (user_id, name)
);

CREATE INDEX shelves_user_id_idx ON shelves (user_id, position);

-- Same reasoning as migration 000009: Supabase exposes every public table
-- through PostgREST, so a new table without RLS would be readable with the
-- public anon key. No policies = no access for anon/authenticated; the Go
-- app connects as the table owner and bypasses RLS.
ALTER TABLE shelves ENABLE ROW LEVEL SECURITY;

-- A library entry sits on at most one shelf, at a position within it. NULL
-- shelf_id means the book is owned but not placed yet. Deleting a shelf
-- un-places its books rather than deleting them.
ALTER TABLE library_entries ADD COLUMN shelf_id uuid REFERENCES shelves(id) ON DELETE SET NULL;
ALTER TABLE library_entries ADD COLUMN sort_index integer NOT NULL DEFAULT 0;

CREATE INDEX library_entries_shelf_id_idx ON library_entries (shelf_id, sort_index);
