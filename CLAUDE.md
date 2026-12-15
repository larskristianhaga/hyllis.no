# Hyllis

Dette er en instruksjonsfil for AI-agenter som jobber i dette repoet. Les den før du gjør endringer.

## Arbeidsflyt

**Commit og push alltid, uten å spørre.** Når en endring er ferdig og testene er grønne: commit den og push den til utviklingsgrenen med én gang. Ikke stopp for å spørre om lov, ikke la arbeid ligge ucommittet, og ikke bare foreslå at det pushes – gjør det. Dette gjelder til bruker sier noe annet i den aktuelle samtalen.

Unntakene er fortsatt som før: pull requests opprettes kun når bruker ber om det, og force-push, omskriving av historikk eller andre destruktive git-operasjoner (f.eks. `git rm --cached .env`, se sikkerhetsnotatet under Lokal utvikling) krever eksplisitt godkjenning.

**Sjekk alltid at deployen gikk gjennom.** Alt som havner på `main` deployes automatisk av `.github/workflows/fly-deploy.yml` (oppslags-API-et først, så web-appen). Etter hver push til `main` – og før du avslutter en session der noe er landet på `main`, inkludert via merget pull request – skal du vente på deploy-kjøringen og fortelle bruker hvordan det gikk:

- Finn kjøringen for commit-en: `gh api -X GET 'repos/larskristianhaga/hyllis.no/actions/workflows/fly-deploy.yml/runs?per_page=5'` (match på `head_sha`).
- Vent til `status: completed`. Poll rolig (~30 s mellom hver sjekk, kjøringen tar typisk 3–6 min, `timeout-minutes: 10`).
- **Grønt:** si det kort, med hvilken commit som er ute.
- **Rødt eller kansellert:** si det eksplisitt – aldri la en feilet deploy passere i stillhet. Hent loggen for det feilende steget (`gh api repos/.../actions/runs/<run_id>/jobs`, så `.../jobs/<job_id>/logs`), si om det var API-et eller web-appen som feilet, og hva feilen var. Rull ikke tilbake og re-deploy ikke uten at bruker ber om det.
- Pusher du kun til utviklingsgrenen (ingenting på `main`), er det ingen deploy å sjekke – si det hvis det er relevant.

## Hva prosjektet er

En app for å holde oversikt over fysiske bøker man eier hjemme. Brukeren skanner ISBN-strekkoden med kameraet, appen slår opp bokmetadata automatisk, og boka legges i brukerens personlige bibliotek.
Man søker/filtrerer senere i eget bibliotek. Støtter norske og engelske bøker. Flerbruker – hver bruker har sitt eget bibliotek.

## Arkitektur

- **To tjenester, én binær:** systemet er delt i en **web-app** (som eier bokhylla) og et **oppslags-API** (som kun slår opp ISBN-er), som deployes som to separate Fly-apper fra samme Docker-image. Ett entrypoint: `main.go` i repo-roten, modus velges med første argument (`run-app web` / `run-app api`; uten argument kjøres begge i samme prosess for lokal utvikling og `docker run`). Legg ikke en ny `cmd/server/main.go` tilbake – den er fjernet med vilje for å unngå duplikat-drift
  - **Web-app** (`internal/webapp` + `internal/shelf`, Fly-app `hyllis`, `fly.toml`): HTMX-sider, statiske filer, Supabase-innloggingen (cookies) og **hele bokhylla**. Eier Postgres (og kjører migrasjonene) og all forretningslogikk for brukerdata: eierskap, duplikat-regler, søk/sortering/paging, validering, profilspeil. Logikken ligger i `internal/shelf.Service`, som tar bruker-id fra den verifiserte sesjonen (`auth.Claims.UserID`) – aldri fra request-input. Har ingen Redis-/Google Books-credentials
  - **Oppslags-API** (`internal/apiserver`, Fly-app `hyllis-api`, `fly.api.toml`): eier Redis og de eksterne ISBN-oppslagene, **ingenting annet** – ingen database, ingen brukerdata. **Offentlig og åpent for alle uten innlogging** (bestemt av bruker 2026-12-14): `https://hyllis-api.fly.dev`, ingen token-krav. Web-appen når det privat via Flycast (`http://hyllis-api.flycast`). Legg ikke inn auth eller fjern de offentlige IP-ene uten å spørre bruker
  - **Kontrakt** (`internal/api`): feilformat, feilkoder og `Client.Lookup`. Web-appen skal aldri importere `internal/lookup` eller Redis-kode – oppslag går kun via `internal/api`. API-et skal aldri importere `internal/db`, `internal/shelf` eller repoene
- **Frontend:** Go + HTMX (server-rendret HTML, ingen separat JS-frontend-rammeverk), kamera i nettleser for skanning
- **Database:** PostgreSQL (Supabase), aksessert via **Bun ORM** (`github.com/uptrace/bun` + `pgdialect`) i `internal/db`, over `pgx/v5`s `database/sql`-adapter. Poolen kjøres med `pgx.QueryExecModeSimpleProtocol` – kreves fordi Supabase sin pooler (PgBouncer, transaction mode) ikke støtter prepared statements. Domenetyper (`book.Book`, `library.Entry`, `user.User`) er fri for ORM-tags; hver repo-fil har egne private `*Model`-structs med `bun:"..."`-tags og mapping til/fra domenetypen
- **Migrasjoner:** `bun/migrate`, filene ligger i `migrations/*.sql` og embedes i binæren via `//go:embed` (`migrations/migrations.go`) – nødvendig fordi distroless-sluttlaget i Dockerfilen kun kopierer den kompilerte binæren, ikke `migrations/`-mappen. `internal/db.RunMigrations(ctx, db)` kjører alle uapplied migrasjoner og er trygg å kalle på hver oppstart (no-op når alt er applied)
- **Auth:** Supabase Auth
- **Cache:** Redis (Fly Redis / Upstash) – kun for eksterne ISBN-oppslag, ikke for brukerdata

To klart adskilte datalag:

- Postgres = sannheten om "hvem eier hvilken bok"
- Redis = cache av "hva betyr denne ISBN-en" (delt på tvers av alle brukere, praktisk talt immutabel data)

## Autentisering

Bruk **Supabase Auth** for registrering/innlogging – ikke bygg egen JWT-løsning i Go. Go-backend validerer Supabase sine access tokens (JWT) på beskyttede endepunkter, men eier ikke selve auth-flyten.

**Implementasjonsstatus:** web-appen (`internal/webapp`) gjør login/register/logout mot Supabase (`internal/auth.Client`) og holder sesjonen i HttpOnly-cookies (`auth.Middleware` verifiserer og refresher). Alle bokhylle-operasjoner scopes til `sub` fra den verifiserte sesjonen. Oppslags-API-et er offentlig og får ingen token. Profilspeilet i `users` oppdateres via `shelf.Service.SyncProfile` etter hver innlogging.

## Regler for bokoppslag

Ved skanning av ny ISBN, følg denne rekkefølgen strengt:

1. Sjekk Redis-cache (`isbn:v3:<isbn13>`, og `isbn:v3:miss:<isbn13>` for husket bom; versjonen bumpes når betydningen av en cachet oppføring endres) først – dette skjer alltid sekvensielt og først, aldri parallelt med noe annet. Et husket bom svarer `not_found` uten å spørre kildene
2. Ved miss: spør **Google Books API**, **Open Library API**, **Nasjonalbibliotekets søke-API** (`nb.no/services/search/v2`) **bibliotekenes.no** (`bibliotekenes.no/api/e-commerce/search/bibsent-suggestions?query=<isbn13>`, Biblioteksentralens produktsøk), **Norli** (`POST norli.no/graphql`, Magento-butikkens GraphQL, `products(filter: {sku: {eq: <isbn13>}})` – SKU er ISBN-en; udokumentert, feltnavnene er lest ut av skjemaet), **ARK Bokhandel** (`ac.cnstrc.com/search/<isbn13>?key=…`, Constructor.io-søket ark.no selv bruker – offentlig søkenøkkel fra nettsidens JS, se `internal/lookup/ark.go`; ark.no selv ligger bak Vercels bot-sjekk og skal ikke skrapes direkte), **Platekompaniet** (Algolia-søket platekompaniet.no selv bruker; app-id, offentlig søkenøkkel og indeks hentes fra `storeConfig` i deres Magento-GraphQL ved første oppslag og på nytt hvis nøkkelen avvises – søket er fuzzy, så kun treff der `isbn` er lik ISBN-en godtas; gir ikke forlag eller sidetall, se `internal/lookup/platekompaniet.go`), **Boktyven** (`GET boktyven.no/api/v1/books/search?q=<isbn13>`, dokumentert API – OpenAPI på `boktyven.no/api/openapi.json` – med token i `X-Access-Token` fra Fly-secreten `BOKTYVEN_API_KEY`; uten den hoppes kilden over. Kun for ikke-kommersiell bruk, og tokenet har kvote (429), så Redis-cachen foran er viktig) og **Cappelen Damm** (`POST <meilisearch-host>/multi-search` mot indeksen `items`, Meilisearch-søket cappelendamm.no selv bruker – offentlig søkenøkkel fra nettsidens JS, se `internal/lookup/cappelendamm.go`; tanum.no videresender hit. Kun forlagets egne titler; søket er fuzzy, så kun treff der `sku` er lik ISBN-en godtas) **parallelt** (goroutines) – ikke sekvensielt. Prioritetsrekkefølgen Google Books > Open Library > NB > bibliotekenes.no > Norli > ARK > Platekompaniet > Boktyven > Cappelen Damm er likevel bindende for *hvilket svar som vinner*: første treff i den rekkefølgen vinner uansett hvilken goroutine som faktisk fullførte først, og bestemmer `source` og alle felt den har. **Tomme felt** (omslag, forlag, år, språk, sider, evt. forfatter) **fylles fra kilder med lavere prioritet**, første kilde som har feltet; `sources` i svaret sier hvilken kilde hvert felt kom fra (lagres ikke i databasen). `Resolve` svarer så snart vinneren er sikker (en kilde har treff og alle kilder over den har svart) og har alle felt; mangler den felt, ventes det inntil `defaultFillWait` (500 ms) på resten før de avbrytes. Henger en kilde med høyere prioritet, gis det opp etter en myk frist (`defaultSoftDeadline`, 2 s fra start), og beste treff så langt brukes. Samtidige oppslag på samme ISBN deler én runde (`singleflight`), og hver kilde har en circuit breaker (5 feil på rad → hoppes over i 1 min, så én prøve). Dette er implementert i `internal/lookup.Service.Resolve` (kalt fra oppslags-API-ets `GET /v1/lookup/{isbn}`) – endre ikke til strengt sekvensielt uten å diskutere med bruker, det var en explisitt ytelses-motivert endring
3. Lagre resultatet i Redis før det returneres: et sikkert og komplett treff uten utløp når alle felt er fylt; mangler det felt (f.eks. ingen kilde hadde omslag) men ingen kilde som kunne fylt dem ble avbrutt, i 90 dager (`defaultIncompleteTTL`, bestemt av bruker 2026-12-15, så en kilde som får omslaget senere får sjansen); et treff valgt etter den myke fristen, eller der en kilde som kunne fylt et tomt felt ble avbrutt, i 24 t (så det prøves på nytt), og et bom i 24 t – men bare når *alle* kildene svarte rent `not_found` (ikke ved feil, timeout eller åpen breaker)

### Hvis alle kildene bommer
Hvis Google Books, Open Library, NB, bibliotekenes.no, Norli, ARK, Platekompaniet, Boktyven og Cappelen Damm alle ikke finner ISBN-en, skal ikke oppslaget feile stille. Brukeren skal få mulighet til å legge inn tittel, forfatter og evt. forlag manuelt, og boka lagres med `kilde: manual` i stedet for en av API-kildene.

## Datamodell

Relasjonell (Postgres), ikke dokument-DB – data skal filtreres/sorteres på kombinasjoner av felt.

- `users` – autentiserte brukere (styres av Supabase Auth)
- `books` – delt bok-metadata (isbn, tittel, forfatter, forlag, år, omslags-URL, kilde). Én rad per ISBN, delt mellom alle brukere. `source`/kilde-kolonnen er begrenset til `google_books | open_library | nb | bibliotekenes | norli | ark | platekompaniet | boktyven | cappelen_damm | manual` via check constraint (migrasjon `000005`, utvidet med `bibliotekenes` i `000006`, `norli` i `000010`, `ark` i `000011`, `platekompaniet` i `000012`, `boktyven` i `000013` og `cappelen_damm` i `000014`)
- `user_books` – kobling bruker↔bok: eierskap, lagt-til-dato, lesestatus (`unread|reading|read`, migrasjon `000008`), evt. notat/plassering (tabellen heter `library_entries`, migrasjon `000004`; redigeres fra bokdetaljsiden via `PATCH /books/{id}`)

Aldri dupliser bok-metadata per bruker – slå opp/opprett i `books`, koble via `user_books`.

### Skanninger hjelper hverandre (berikelse av delte bøker)
Bestemt av bruker 2026-12-15: når et oppslag finner noe den delte `books`-raden mangler, fylles det inn for alle som eier boka (`shelf.Service.Enrich`, regelen i `book.Enrich`, atomisk via compare-and-swap `book.Repository.Swap`):
- Kalles fra `POST /books/scan` etter hvert vellykket oppslag – både når en annen bruker skanner boka, og når eieren skanner den på nytt og raden er ufullstendig (`Book.Incomplete`: `manual` eller mangler felt)
- Tomme felt fylles; eksisterende verdier overskrives aldri. Unntak: en `manual`-rad erstattes av kildens data (ikke-tomme felt vinner, `source` blir kildens)
- **Kun oppslagsresultater** beriker – aldri data fra skjema (`/books/confirm`, `/books/manual`) eller CSV-import, som brukeren kontrollerer, og aldri en bok med `source: manual`. Flytt ikke berikelsen inn i `save`-stien, der dataene kommer fra skjema

**Migrasjoner ved oppstart:** web-appen (`main.go` → `webServers` → `newDB`) kjører `db.RunMigrations` hver gang den starter. I `web`-modus er `DATABASE_URL` påkrevd (oppstart feiler uten); kun kombinert lokal modus faller tilbake til minne-repoer. Oppslags-API-et rører aldri databasen.

### Duplikat-regler
- Unik constraint på `books.isbn` – én rad per ISBN, uansett hvor mange brukere som eier boka
- Unik constraint på `(user_id, book_id)` i `user_books` – forhindrer at samme bok legges til flere ganger for samme bruker ved dobbel-scan eller dobbelttrykk
- Ved forsøk på å legge til en bok brukeren allerede har: returner eksisterende rad i stedet for å feile eller opprette duplikat

## Endepunkter

### Oppslags-API (`internal/apiserver`, JSON, offentlig, ingen auth)

- `GET /v1/lookup/{isbn}` – cache → eksterne API-er, **lagrer ingenting**. Svaret er en `book.Book` med `sources` (felt → kilde). 404 `not_found` når alle kilder bommer, 400 `invalid_isbn` ved ugyldig ISBN. **Eneste endepunkt som snakker med eksterne tjenester**, og eneste `/v1`-endepunkt
- `GET /health`
- Feil er `{"code": "...", "message": "..."}` med kodene i `internal/api`

### Web-app (`internal/webapp`, HTML/HTMX, ikke JSON)

All bokhylle-logikk kjøres i prosess via `internal/shelf.Service` mot Postgres; feil er typede sentinel-feil (`shelf.ErrNotFound`, `shelf.ErrInvalidStatus`, …) som web-appen mapper til norske meldinger.

- Skannesiden (`/scan`) har en klientside-logg "Skannet nå": kameraet pauses aldri, hver ny kode får sin egen rad (`scan-item`-partialen) som fylles når oppslaget svarer, og alle skann-endepunktene under svarer med én slik rad. "Legg til automatisk" er standard (huskes i `localStorage`), loggen huskes i `sessionStorage`
- `POST /books/scan` – ISBN fra kamera/manuelt felt → sjekker først om brukeren eier boka (`shelf.GetByISBN`), ellers `GET /v1/lookup` mot oppslags-API-et; preview, eller lagring ved "auto". Ved `not_found` rendres manuelt utfyllingsskjema
- `POST /books/confirm`, `POST /books/manual` (`kilde: manual`) → `shelf.Add` (returnerer eksisterende oppføring ved duplikat)
- `GET /library` (alias `GET /books`), `GET /books/search` (htmx-partial) → `shelf.List` (`PerPage: -1` = alt, brukes av CSV-eksport)
- `GET|PATCH|DELETE /books/{id}` – `id` er library entry-id, aldri `books.id`. Andres oppføringer gir 404. DELETE svarer 204 + `HX-Redirect: /library` ved htmx-kall, men med `?from=scan` ("Angre" i skanneloggen) svarer den med raden i fjernet-tilstand i stedet
- `GET /library/export.csv`, `POST /library/import` – CSV-formatet håndteres i web-appen; import (maks 5000) bruker kun data fra fila, ingen oppslag

Autentisering skjer via Supabase Auth (se eget avsnitt) – ingen egne `/auth/*`-endepunkter i Go-backend.

Viktig prinsipp: lookup er den eneste operasjonen som snakker med eksterne tjenester. Alt søk i egen bokhylle skal være rent lokalt mot Postgres og dermed alltid raskt, uavhengig av bibliotekstørrelse.

## Søk og filtrering i eget bibliotek

- Søket kjøres i web-appen mot Postgres (`shelf.pageOf`), aldri i oppslags-API-et.
- Søk er **fuzzy/skrivefeil-tolerant** (`internal/fuzzy`, avhengighetsfri – substring-match per ord med Levenshtein-fallback), ikke eksakt substring-match. Matcher på tittel + forfatter.
- Feltvelgeren i biblioteket ("Vis kun bøker med …") er **rent kosmetisk utvisning** – den påvirker aldri hva søket matcher på, bare hvilke felt som vises i resultatlisten. Søk og filter er to uavhengige ting; kobl dem ikke sammen igjen.
- Resultater sorteres deterministisk (nyeste `created_at` først, ISBN som tiebreak) – viktig i minne-repoet siden Go's map-iterasjon ellers gir tilfeldig rekkefølge.

## Forsidehilsen

Forsiden (`GET /`) viser en liten, morsom melding på norsk øverst i heroen — en ny hver gang sida lastes.

- Meldingene bor i `internal/quip`: avhengighetsfri og ren, uten database, klokke eller HTTP. `quip.Pick(facts, rnd)` plukker tilfeldig blant kandidatene som passer. Hver kandidat har `when` (når den gjelder) og `weight` (1 = vanlig, 2 = en vi liker å vise, f.eks. klokkeslett-linjene, 3 = sjelden godbit). Nye linjer legges bare til i `candidates` – ingen annen kode trenger å endres
- Fakta-grunnlaget er `quip.Facts`: lokal tid pluss hele biblioteket i tall. Web-appen henter tallene med `shelf.Service.Snapshot` (ett gjennomløp av brukerens rader – gir både "Nylig lagt til" og `shelf.Stats`) og mapper dem i `webapp.quipFacts`. `internal/shelf` kan ingenting om vitser, og `internal/quip` ingenting om bokhyller
- **Ikke-innloggede ser kun klokke- og kalenderlinjer.** Alt som nevner "hylla di" ligger bak `Facts.LoggedIn` (helper-en `shelf(...)` i `quip`), og faktaene hentes aldri for en besøkende uten sesjon. Samme fallback brukes hvis databasen feiler – da er det bedre med en nøytral linje enn "hylla er tom"
- Klokkeslett og måned tolkes i **Europe/Oslo** (`internal/webapp/clock.go`), ikke UTC – 23:30 i Oslo er "late night reading". Derfor importerer den fila `time/tzdata`: distroless-imaget har ingen `/usr/share/zoneinfo`, og uten embedding ville tidssonen falt tilbake til UTC
- Det er alltid minst én linje som passer (`fallback_shelf`), så forsiden står aldri uten hilsen

## Frontend-regler

- **HTMX + Go**: server-rendrer HTML-fragmenter fra Go, HTMX håndterer partial page updates. Ikke introduser React/Vue eller lignende SPA-rammeverk.
- Strekkodeskanning: `BarcodeDetector` (nettleser-API) som primær, `zxing-js` som fallback for nettlesere uten native støtte. Skanning skjer client-side i vanlig JS (dette er det ene unntaket fra "ingen egen JS-frontend" – strekkodelesing krever kamera-tilgang i nettleseren)
- ISBN-strekkoden er standard EAN-13 – ikke bygg egen bok-spesifikk dekodingslogikk
- Vis lasteindikator ved skann/legg-til (kan ta et par hundre ms ved cache-miss mot eksterne API-er) – bruk HTMX sin innebygde loading-indicator-støtte (`hx-indicator`)
- Kamera krever HTTPS

## Miljøvariabler

Secrets i Fly.io, fordelt på de to appene – ingen av dem skal ha den andres:

- **`hyllis` (web):** `DATABASE_URL` (Supabase Postgres), `SUPABASE_URL` / `SUPABASE_ANON_KEY` (login/refresh/JWKS). `API_URL` står som vanlig env i `fly.toml`. Skal **ikke** ha `REDIS_URL`, `GOOGLE_BOOKS_API_KEY`, `BOKTYVEN_API_KEY` eller `SUPABASE_SERVICE_ROLE_KEY`
- **`hyllis-api` (oppslag):** `REDIS_URL` (Fly Redis/Upstash), `GOOGLE_BOOKS_API_KEY` (server-side kun), `BOKTYVEN_API_KEY` (token til Boktyven-API-et; valgfri, uten den hoppes Boktyven over). Skal **ikke** ha `DATABASE_URL` eller Supabase-secrets
- `PORT` (web 8080, API 8081), og i kombinert lokal modus `API_PORT` (default 8081, kun loopback)

### Lokal utvikling

`main.go` kaller `godotenv.Load()` først i `main()` for å lese en lokal `.env`-fil – rent utviklingsverktøy, feiler stille (ignorert error) hvis filen ikke finnes, så Docker/Fly (som injiserer ekte env-vars) er upåvirket. Uten argument kjører `go run .` både API (127.0.0.1:8081) og web (8080) i samme prosess. Mangler `DATABASE_URL`/`REDIS_URL` lokalt (kombinert modus), faller hhv. web-appen tilbake til in-memory repoer og API-et til `lookup.NoopCache` i stedet for å feile ved oppstart.

**⚠️ Sikkerhet:** `.env` skal aldri committes med ekte secrets. Sjekk `git status`/`git ls-files` før du rører denne filen – den har historisk vært git-tracked med ekte Redis- og Supabase-credentials i working tree. Hvis den er tracked: foreslå `git rm --cached .env` + commit, og flagg for bruker at eksponerte credentials bør roteres. Gjør ikke dette selv uten explisitt bekreftelse fra bruker – det er destruktivt/uigjenkallelig nok til å kreve godkjenning.

## Driftsnotater

- Deploy (`.github/workflows/fly-deploy.yml`) kjører oppslags-API-et først (`fly.api.toml`, offentlige IP-er), så web-appen (`fly.toml`, eier DB og migrasjoner). Rekkefølgen er trygg fordi API-et tar imot kall både med og uten token. Hver app har sitt eget app-scopede deploy-token som GitHub-secret: `FLY_API_TOKEN_API` (hyllis-api) og `FLY_API_TOKEN` (hyllis)
- Ingen av appene har lokal persistent state – all data i Postgres/Redis, så appen kan restartes/skaleres fritt
- Ingen Fly Volume nødvendig
- `DATABASE_URL` peker til ekstern Supabase-instans