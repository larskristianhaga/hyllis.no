-- Supabase exposes every table in the public schema through its REST API
-- (PostgREST), reachable with the public anon key. Without RLS, anyone with
-- that key could read/write these tables directly, bypassing the Go API.
--
-- Enabling RLS with no policies denies all access to the anon/authenticated
-- roles. The Go API is unaffected: it connects as the table owner, and owners
-- bypass RLS (we deliberately do not use FORCE ROW LEVEL SECURITY).
ALTER TABLE users ENABLE ROW LEVEL SECURITY;
ALTER TABLE books ENABLE ROW LEVEL SECURITY;
ALTER TABLE library_entries ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS bun_migrations ENABLE ROW LEVEL SECURITY;
ALTER TABLE IF EXISTS bun_migration_locks ENABLE ROW LEVEL SECURITY;
