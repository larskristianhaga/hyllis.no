-- The colours the front and back pictures are mostly made of, most of the
-- picture first, as '#rrggbb' (see internal/palette). Derived from the
-- images rather than reported by any provider, which is why they are
-- filled by the lookup service and by the backfill job rather than by a
-- source.
--
-- These are NOT the colour of the spine. A spine is very often white,
-- black or the publisher's own colour however loud the front is, and no
-- provider gives us a picture of one to check against (ARK has only
-- 'default-*' and 'backcover-*'). They are a signal for arranging a
-- shelf; nothing may draw a spine with them.
ALTER TABLE books ADD COLUMN cover_colors text[];
ALTER TABLE books ADD COLUMN back_cover_colors text[];
