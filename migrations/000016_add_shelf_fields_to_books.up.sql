-- Fields a shelf drawing needs, which only the Norwegian booksellers
-- report (ARK's product search; see internal/lookup/ark.go):
--   format        the binding, which decides how tall the book stands
--   back_cover_url the back of the jacket — most covers are one print
--                 wrapping front, spine and back, so both ends together
--                 are what will tell us the spine colour
--   categories    the subject/genre labels, broadest first, in the
--                 provider's own words
ALTER TABLE books ADD COLUMN format text;
ALTER TABLE books ADD CONSTRAINT books_format_check
    CHECK (format IS NULL OR format IN ('pocket', 'heftet', 'fleksibind', 'kartonert', 'innbundet', 'spiral'));
ALTER TABLE books ADD COLUMN back_cover_url text;
ALTER TABLE books ADD COLUMN categories text[];
