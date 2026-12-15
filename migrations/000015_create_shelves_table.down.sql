DROP INDEX IF EXISTS library_entries_shelf_id_idx;
ALTER TABLE library_entries DROP COLUMN sort_index;
ALTER TABLE library_entries DROP COLUMN shelf_id;
DROP TABLE shelves;
