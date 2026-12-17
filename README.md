# hyllis.no

This repository contains the sourcecode for the website [hyllis.no](https://hyllis.no/)

A webpage for keeping track of physical books you own at home. The user scans the ISBN barcode with their camera, the app automatically looks up book metadata, and the book is added to the user's
personal library. The user can later search/filter in their own library. Supports Norwegian and English books. Multi-user – each user has their own library.

## Architecture

Two services built from one binary/image:

- **Web app** (`run-app web`, Fly app `hyllis`, [fly.toml](fly.toml)) – HTMX pages, the Supabase login flow and the user's bookshelf, read and written directly in Postgres. Calls the lookup API at `API_URL` only to resolve a scanned ISBN.
- **Lookup API** (`run-app api`, Fly app `hyllis-api`, [fly.api.toml](fly.api.toml)) – resolves an ISBN via the Redis cache and the external providers (Google Books, Open Library, NB, bibliotekenes.no, Norli, ARK, Platekompaniet, Boktyven, Cappelen Damm). No user data, no database. Public: anyone can call `GET /v1/lookup/{isbn}` at `https://hyllis-api.fly.dev` without logging in. The web app reaches it privately over Flycast.

The web app runs in Fly's `arn` (Stockholm), next to the Supabase project it reads on every page; the lookup API runs in `ams` (Amsterdam), next to its Redis. `primary_region` only decides where new machines are created — see the comments in [fly.toml](fly.toml).

## Running locally

Without arguments the binary runs both services in one process (API on `127.0.0.1:8081`, web on `:8080`):

```bash
docker run -it --rm -p 8080:8080 $(docker build -q .)
```

## First-time setup on Fly

```bash
fly apps create hyllis-api
fly ips allocate-v6 -a hyllis-api
fly ips allocate-v4 --shared -a hyllis-api
fly ips allocate-v6 --private -a hyllis-api
fly secrets set -a hyllis-api REDIS_URL=... GOOGLE_BOOKS_API_KEY=... BOKTYVEN_API_KEY=...
fly secrets set -a hyllis DATABASE_URL=... SUPABASE_URL=... SUPABASE_ANON_KEY=...
fly deploy -c fly.api.toml
fly deploy -c fly.toml
```

The web app refuses to start in `web` mode without `DATABASE_URL`, and neither app should hold the other's secrets: `hyllis` has no `REDIS_URL`/`GOOGLE_BOOKS_API_KEY`/`BOKTYVEN_API_KEY`, `hyllis-api` has no `DATABASE_URL`.
