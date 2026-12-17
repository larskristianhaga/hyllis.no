# Hyllis

Dette er en instruksjonsfil for AI-agenter som jobber i dette repoet. Les den før du gjør endringer.

## Arbeidsflyt

**Commit og push alltid, uten å spørre.** Når en endring er ferdig og testene er grønne: commit den og push den til utviklingsgrenen med én gang. Ikke stopp for å spørre om lov, ikke la arbeid ligge ucommittet, og ikke bare foreslå at det pushes – gjør det. Dette gjelder til bruker sier noe annet i den aktuelle samtalen.

**Få endringen inn i kodebasen, ikke inn i en pull request** (bestemt av bruker 2026-12-16). Når bruker sier at noe skal ut, betyr det hele veien til `main` – ikke en PR som venter på at de trykker på en knapp. Lag ikke en PR som mellomstasjon, og spør ikke om lov til å merge når bruker allerede har sagt at det skal ut. Vent på at CI er grønn, og merg så. Lag en pull request kun når bruker eksplisitt ber om en PR som sådan.

Unntakene er fortsatt som før: force-push, omskriving av historikk eller andre destruktive git-operasjoner (f.eks. `git rm --cached .env`, se sikkerhetsnotatet under Lokal utvikling) krever eksplisitt godkjenning.

## Hva prosjektet er

En app for å holde oversikt over fysiske bøker man eier hjemme. Brukeren skanner ISBN-strekkoden med kameraet, appen slår opp bokmetadata automatisk, og boka legges i brukerens personlige bibliotek.
Man søker/filtrerer senere i eget bibliotek. Støtter norske og engelske bøker. Flerbruker – hver bruker har sitt eget bibliotek.

## Arkitektur

- **To tjenester, én binær:** systemet er delt i en **web-app** (som eier bokhylla) og et **oppslags-API** (som kun slår opp ISBN-er), som deployes som to separate Fly-apper fra samme Docker-image. Ett entrypoint: `main.go` i repo-roten, modus velges med første argument (`run-app web` / `run-app api` / `run-app backfill`; uten argument kjøres begge tjenestene i samme prosess for lokal utvikling og `docker run`). Legg ikke en ny `cmd/server/main.go` tilbake – den er fjernet med vilje for å unngå duplikat-drift
  - **Web-app** (`internal/webapp` + `internal/shelf`, Fly-app `hyllis`, `fly.toml`): HTMX-sider, statiske filer, Supabase-innloggingen (cookies) og **hele bokhylla**. Eier Postgres (og kjører migrasjonene) og all forretningslogikk for brukerdata: eierskap, duplikat-regler, søk/sortering/paging, validering, profilspeil. Logikken ligger i `internal/shelf.Service`, som tar bruker-id fra den verifiserte sesjonen (`auth.Claims.UserID`) – aldri fra request-input. Har ingen Redis-/Google Books-credentials
  - **Oppslags-API** (`internal/apiserver`, Fly-app `hyllis-api`, `fly.api.toml`): eier Redis, de eksterne ISBN-oppslagene og omslagshentingen (`internal/cover`), **ingenting annet** – ingen database, ingen brukerdata. **Offentlig og åpent for alle uten innlogging** (bestemt av bruker 2026-12-14): `https://hyllis-api.fly.dev`, ingen token-krav. Web-appen når det privat via Flycast (`http://hyllis-api.flycast`). Legg ikke inn auth eller fjern de offentlige IP-ene uten å spørre bruker
  - **Utgående henting av fremmede URL-er** (`internal/safefetch`, avhengighetsfri): omslags-URL-er kommer ut av kildenes JSON, og å hente dem med en vanlig `http.Client` er SSRF. `safefetch.NewClient` snakker kun HTTPS, følger maks 3 redirects og nekter å koble til adresser som ikke er offentlig rutbare – sjekken sitter i dialerens `Control`-hook, som ser IP-en **etter** DNS-oppslag og kjører på nytt for hver redirect, så et vertsnavn som peker på 127.0.0.1 eller Fly sitt 6PN fanges også. `safefetch.NormalizeHTTPS` oppgraderer `http://` og forkaster alt annet (`file:`, `javascript:`, `data:`, relative stier). **Begge** som henter bilder – omslagsreléet (`internal/cover`) og fargeuttrekket (`lookup.HTTPColorist`) – skal gå gjennom den; bygg aldri en `http.Client` selv for en URL som kom utenfra
- **Kontrakt** (`internal/api`): feilformat, feilkoder, `api.Image` og `Client.Lookup`/`Client.Cover`. Web-appen skal aldri importere `internal/lookup`, `internal/cover` eller Redis-kode – oppslag og omslag går kun via `internal/api`. API-et skal aldri importere `internal/db`, `internal/shelf` eller repoene
- **Frontend:** Go + HTMX (server-rendret HTML, ingen separat JS-frontend-rammeverk), kamera i nettleser for skanning
- **Database:** PostgreSQL (Supabase), aksessert via **Bun ORM** (`github.com/uptrace/bun` + `pgdialect`) i `internal/db`, over `pgx/v5`s `database/sql`-adapter. Poolen kjøres med `pgx.QueryExecModeSimpleProtocol` – kreves fordi Supabase sin pooler (PgBouncer, transaction mode) ikke støtter prepared statements. Domenetyper (`book.Book`, `library.Entry`, `user.User`) er fri for ORM-tags; hver repo-fil har egne private `*Model`-structs med `bun:"..."`-tags og mapping til/fra domenetypen
- **Migrasjoner:** `bun/migrate`, filene ligger i `migrations/*.sql` og embedes i binæren via `//go:embed` (`migrations/migrations.go`) – nødvendig fordi distroless-sluttlaget i Dockerfilen kun kopierer den kompilerte binæren, ikke `migrations/`-mappen. `internal/db.RunMigrations(ctx, db)` kjører alle uapplied migrasjoner og er trygg å kalle på hver oppstart (no-op når alt er applied)
- **Auth:** Supabase Auth
- **Cache:** Redis (Fly Redis / Upstash) – kun for eksterne ISBN-oppslag (`isbn:v5:`) og hentede omslagsbilder (`cover:v1:`), ikke for brukerdata

To klart adskilte datalag:

- Postgres = sannheten om "hvem eier hvilken bok"
- Redis = cache av "hva betyr denne ISBN-en" (delt på tvers av alle brukere, praktisk talt immutabel data)

## Autentisering

Bruk **Supabase Auth** for registrering/innlogging – ikke bygg egen JWT-løsning i Go. Go-backend validerer Supabase sine access tokens (JWT) på beskyttede endepunkter, men eier ikke selve auth-flyten.

**Implementasjonsstatus:** web-appen (`internal/webapp`) gjør login/register/logout mot Supabase (`internal/auth.Client`) og holder sesjonen i HttpOnly-cookies (`auth.Middleware` verifiserer og refresher). Alle bokhylle-operasjoner scopes til `sub` fra den verifiserte sesjonen. Oppslags-API-et er offentlig og får ingen token. Profilspeilet i `users` oppdateres via `shelf.Service.SyncProfile` etter hver innlogging.

## Regler for bokoppslag

Ved skanning av ny ISBN, følg denne rekkefølgen strengt:

1. Sjekk Redis-cache (`isbn:v5:<isbn13>`, og `isbn:v5:miss:<isbn13>` for husket bom; versjonen bumpes når betydningen av en cachet oppføring endres) først – dette skjer alltid sekvensielt og først, aldri parallelt med noe annet. Et husket bom svarer `not_found` uten å spørre kildene
2. Ved miss: spør **Google Books API**, **Open Library API**, **Nasjonalbibliotekets søke-API** (`nb.no/services/search/v2`) **bibliotekenes.no** (`bibliotekenes.no/api/e-commerce/search/bibsent-suggestions?query=<isbn13>`, Biblioteksentralens produktsøk), **Norli** (`POST norli.no/graphql`, Magento-butikkens GraphQL, `products(filter: {sku: {eq: <isbn13>}})` – SKU er ISBN-en; udokumentert, feltnavnene er lest ut av skjemaet), **ARK Bokhandel** (`ac.cnstrc.com/search/<isbn13>?key=…`, Constructor.io-søket ark.no selv bruker – offentlig søkenøkkel fra nettsidens JS, se `internal/lookup/ark.go`; ark.no selv ligger bak Vercels bot-sjekk og skal ikke skrapes direkte), **Platekompaniet** (Algolia-søket platekompaniet.no selv bruker; app-id, offentlig søkenøkkel og indeks hentes fra `storeConfig` i deres Magento-GraphQL ved første oppslag og på nytt hvis nøkkelen avvises – søket er fuzzy, så kun treff der `isbn` er lik ISBN-en godtas; gir ikke forlag eller sidetall, se `internal/lookup/platekompaniet.go`), **Boktyven** (`GET boktyven.no/api/v1/books/search?q=<isbn13>`, dokumentert API – OpenAPI på `boktyven.no/api/openapi.json` – med token i `X-Access-Token` fra Fly-secreten `BOKTYVEN_API_KEY`; uten den hoppes kilden over. Kun for ikke-kommersiell bruk, og tokenet har kvote (429), så Redis-cachen foran er viktig) og **Cappelen Damm** (`POST <meilisearch-host>/multi-search` mot indeksen `items`, Meilisearch-søket cappelendamm.no selv bruker – offentlig søkenøkkel fra nettsidens JS, se `internal/lookup/cappelendamm.go`; tanum.no videresender hit. Kun forlagets egne titler; søket er fuzzy, så kun treff der `sku` er lik ISBN-en godtas) **parallelt** (goroutines) – ikke sekvensielt. Prioritetsrekkefølgen Google Books > Open Library > NB > bibliotekenes.no > Norli > ARK > Platekompaniet > Boktyven > Cappelen Damm er likevel bindende for *hvilket svar som vinner*: første treff i den rekkefølgen vinner uansett hvilken goroutine som faktisk fullførte først, og bestemmer `source` og alle felt den har. **Tomme felt** (omslag, forlag, år, språk, sider, innbinding, bakside, kategorier, evt. forfatter) **fylles fra kilder med lavere prioritet**, første kilde som har feltet; `sources` i svaret sier hvilken kilde hvert felt kom fra (lagres ikke i databasen). `bookField.core` skiller feltene som avgjør om svaret er *komplett* (og dermed kan caches for godt) fra de tre som kun ARK rapporterer (`format`, `back_cover_url`, `categories`) – å kreve dem ville holdt nesten alle bøker, og alle utenlandske for alltid, utenfor den permanente cachen. `Resolve` svarer så snart vinneren er sikker (en kilde har treff og alle kilder over den har svart) og har alle felt; mangler den felt, ventes det inntil `defaultFillWait` (500 ms) på resten før de avbrytes. Henger en kilde med høyere prioritet, gis det opp etter en myk frist (`defaultSoftDeadline`, 2 s fra start), og beste treff så langt brukes. Samtidige oppslag på samme ISBN deler én runde (`singleflight`), og hver kilde har en circuit breaker (5 feil på rad → hoppes over i 1 min, så én prøve). Dette er implementert i `internal/lookup.Service.Resolve` (kalt fra oppslags-API-ets `GET /v1/lookup/{isbn}`) – endre ikke til strengt sekvensielt uten å diskutere med bruker, det var en explisitt ytelses-motivert endring
3. Etter at vinneren er merget hentes forside- og baksidebildet (parallelt, eget budsjett) og dominantfargene trekkes ut – det eneste steget i et oppslag som henter noe annet enn metadata, og det eneste som er rent «best effort»
4. Lagre resultatet i Redis før det returneres: et sikkert og komplett treff uten utløp når alle felt er fylt; mangler det felt (f.eks. ingen kilde hadde omslag) men ingen kilde som kunne fylt dem ble avbrutt, i 90 dager (`defaultIncompleteTTL`, bestemt av bruker 2026-12-15, så en kilde som får omslaget senere får sjansen); et treff valgt etter den myke fristen, eller der en kilde som kunne fylt et tomt felt ble avbrutt, i 24 t (så det prøves på nytt), og et bom i 24 t – men bare når *alle* kildene svarte rent `not_found` (ikke ved feil, timeout eller åpen breaker)

### Hvis alle kildene bommer
Hvis Google Books, Open Library, NB, bibliotekenes.no, Norli, ARK, Platekompaniet, Boktyven og Cappelen Damm alle ikke finner ISBN-en, skal ikke oppslaget feile stille. Brukeren skal få mulighet til å legge inn tittel, forfatter og evt. forlag manuelt, og boka lagres med `kilde: manual` i stedet for en av API-kildene.

## Datamodell

Relasjonell (Postgres), ikke dokument-DB – data skal filtreres/sorteres på kombinasjoner av felt.

- `users` – autentiserte brukere (styres av Supabase Auth)
- `books` – delt bok-metadata (isbn, tittel, forfatter, forlag, år, omslags-URL, kilde, og fra migrasjon `000016` innbinding, bakside-URL og kategorier, fra `000017` omslagsfarger). Én rad per ISBN, delt mellom alle brukere. `source`/kilde-kolonnen er begrenset til `google_books | open_library | nb | bibliotekenes | norli | ark | platekompaniet | boktyven | cappelen_damm | manual` via check constraint (migrasjon `000005`, utvidet med `bibliotekenes` i `000006`, `norli` i `000010`, `ark` i `000011`, `platekompaniet` i `000012`, `boktyven` i `000013` og `cappelen_damm` i `000014`). `format` er begrenset til `pocket | heftet | fleksibind | kartonert | innbundet | spiral` via check constraint (`000016`); e-bøker og lydbøker normaliseres til tomt – de har ingen rygg. `categories`, `cover_colors` og `back_cover_colors` er `text[]`; fargene er `#rrggbb` og er **aldri** ryggens farge (se Hylledesign)
- `user_books` – kobling bruker↔bok: eierskap, lagt-til-dato, lesestatus (`unread|reading|read`, migrasjon `000008`), evt. notat (tabellen heter `library_entries`, migrasjon `000004`; lesestatus og notat redigeres fra bokdetaljsiden via `PATCH /books/{id}`)
- `shelves` – brukerens fysiske bokhyller (migrasjon `000015`): navn, `position` (rekkefølge ovenfra og ned), unikt navn per bruker. `library_entries.shelf_id` + `sort_index` plasserer en bok på én hylle, venstre til høyre; `shelf_id` NULL = eid, men ikke satt i hylle. Å slette en hylle sletter aldri bøker (`ON DELETE SET NULL`)

**Fritekst-plasseringen er fjernet** (bestemt av bruker 2026-12-16). Feltet «Plassering» på bokdetaljsiden ga ingen verdi ved siden av ekte hyller, så det er borte fra malen, `shelf.Item`/`AddRequest`/`EntryUpdate`, `library.Entry`, Bun-modellen og CSV-en. Kolonnen `library_entries.location` fra migrasjon `000004` står fortsatt i databasen, men er med vilje utelatt fra `entryModel`, så verken lesing eller skriving rører den og det brukeren allerede har skrevet blir ikke slettet. Bygg den ikke opp igjen; skal kolonnen droppes, er det en egen migrasjon bruker må be om. En eldre CSV-eksport med `location`-kolonne importeres fortsatt – ukjente kolonner ignoreres (`TestImportIgnoresTheOldLocationColumn`)

**En hylle har ingen mål.** Den er bare en ordnet liste: du fyller den til den ser full ut og lager en ny (bestemt av bruker 2026-12-15). Legg ikke inn bredde/høyde på `shelves` og spør ikke brukeren om centimeter – kapasiteten følger av bøkene som faktisk står der (`SpineSumMM`). Hyllene er den eneste plasseringen

Aldri dupliser bok-metadata per bruker – slå opp/opprett i `books`, koble via `user_books`.

### Skanninger hjelper hverandre (berikelse av delte bøker)
Bestemt av bruker 2026-12-15: når et oppslag finner noe den delte `books`-raden mangler, fylles det inn for alle som eier boka (`shelf.Service.Enrich`, regelen i `book.Enrich`, atomisk via compare-and-swap `book.Repository.Swap`):
- Kalles fra `POST /books/scan` etter hvert vellykket oppslag – både når en annen bruker skanner boka, og når eieren skanner den på nytt og raden er ufullstendig (`Book.Incomplete`: `manual` eller mangler felt)
- Tomme felt fylles; eksisterende verdier overskrives aldri. Unntak: en `manual`-rad erstattes av kildens data (ikke-tomme felt vinner, `source` blir kildens)
- **Kun oppslagsresultater** beriker – aldri data fra skjema (`/books/confirm`, `/books/manual`) eller CSV-import, som brukeren kontrollerer. Det er *kilden til oppslaget* som må være en API-kilde: `book.Enrich` er en no-op når `found.Source` er tom eller `manual`. Den lagrede raden kan derimot gjerne være `manual` – da er det den som erstattes (forrige kulepunkt). Flytt ikke berikelsen inn i `save`-stien, der dataene kommer fra skjema

### Etterfylling av gamle rader (`run-app backfill`)
Berikelsen over gjelder kun bøker som faktisk blir skannet. Rader som ble lagret før en kilde begynte å gi et felt – f.eks. alle bøkene fra før ARK-provideren ga innbinding – blir aldri bedre av seg selv, og en hylle tegnet av rader uten innbinding er helt flat (alle `DefaultHeightMM`). `internal/backfill` går gjennom radene i stedet, så hyllene får ekte høyder uten at bruker må skanne hele biblioteket på nytt:

- **Engangsjobb, ikke en server.** Den kjører til den er ferdig og avslutter. Den trenger web-appens `DATABASE_URL` *og* `API_URL` (ingenting av API-ets – den snakker med oppslags-API-et over HTTP som web-appen gjør). Flagg: `-dry-run` (slår opp alt og rapporterer hva som ville endret seg, uten å skrive), `-limit N` (stopp etter N oppslag), `-delay` (pause mellom oppslag, default 1 s)
- **Å kjøre den:** lokalt mot samme database er enklest og er måten den er verifisert på: `DATABASE_URL=<supabase> API_URL=https://hyllis-api.fly.dev go run . backfill -dry-run`. På Fly kjøres den som en engangsmaskin fra samme image (`run-app backfill`), med `API_URL=http://hyllis-api.flycast`; husk at sluttlaget er distroless og *ikke har noe skall*, så kommandoen må exec-es direkte, ikke via `sh -c`
- **Samme regler som skanning.** Jobben sender kun oppslagsresultater til `shelf.Service.Enrich` – den har ingen egne skriveregler, og `book.Enrich` avgjør alt. Den kjører med vilje **ikke** migrasjoner: web-appen eier skjemaet, og en batch-jobb har ikke noe med å endre det under den
- **Full resynk: `-all`.** Uten flagget slås kun rader med hull opp (`worthALookup`). Med `-all` slås *hver* bok med ISBN opp på nytt. Det er dette som brukes etter en cache-versjonsbump: v5-nøklene gjør at første oppslag av en hvilken som helst ISBN går ut til kildene igjen og henter begge bildene på nytt, så en `-all`-kjøring rett etter en bump er en ekte resynk – ikke en lapping av hull. Kjøres den en gang til uten at versjonen er bumpet, treffer den cachen og er billig, men da er det heller ingen ny data å hente
- **Resynk overskriver ikke.** `-all` fyller fortsatt bare tomme felt (`book.Enrich`); en verdi som allerede står der blir værende, også om kilden nå sier noe annet. Unntaket er som før en `manual`-rad, som erstattes. Vil du erstatte feil data, er det en annen operasjon enn denne
- **Trygg å kjøre på nytt.** Andre kjøring er stort sett cache-treff og endrer ingenting. Kandidatene er `Book.Incomplete()`, så rader ARK ikke kan fullføre (ARK gir ikke sidetall) blir slått opp igjen ved hver kjøring – billig, men ikke gratis; det er derfor `-delay` finnes
- **En håndskrevet rad blir erstattet** av kildens data, slik regelen sier. Det er det eneste tilfellet der en eksisterende verdi endres, så jobben teller det for seg (`replaced_manual`) og logger hvilke felt som faktisk endret seg, tittel og forfatter inkludert. Kjør `-dry-run` først hvis det er mange `manual`-rader
- `internal/backfill` er fri for database-, HTTP- og Redis-kode: den tar tre små grensesnitt (`Books`, `Lookups`, `Enricher`) og wires i `main.go` (`runBackfill`)

**Migrasjoner ved oppstart:** web-appen (`main.go` → `webServers` → `newDB`) kjører `db.RunMigrations` hver gang den starter. I `web`-modus er `DATABASE_URL` påkrevd (oppstart feiler uten); kun kombinert lokal modus faller tilbake til minne-repoer. Oppslags-API-et rører aldri databasen.

### Duplikat-regler
- Unik constraint på `books.isbn` – én rad per ISBN, uansett hvor mange brukere som eier boka
- Unik constraint på `(user_id, book_id)` i `user_books` – forhindrer at samme bok legges til flere ganger for samme bruker ved dobbel-scan eller dobbelttrykk
- Ved forsøk på å legge til en bok brukeren allerede har: returner eksisterende rad i stedet for å feile eller opprette duplikat

## Endepunkter

### Oppslags-API (`internal/apiserver`, JSON, offentlig, ingen auth)

- `GET /v1/lookup/{isbn}` – cache → eksterne API-er, **lagrer ingenting**. Svaret er en `book.Book` med `sources` (felt → kilde). 404 `not_found` når alle kilder bommer, 400 `invalid_isbn` ved ugyldig ISBN. **Eneste endepunkt som snakker med eksterne tjenester**, og eneste `/v1`-endepunkt
- `GET /v1/cover?url=<omslags-URL>` – henter bildet fra kilden som hoster det og svarer med bytene (`internal/cover`). Cachet i Redis: treff 30 dager, bom 24 t. **Lagrer ingenting i databasen**, og er sammen med `/v1/lookup` det eneste som snakker med eksterne tjenester
- `GET /health`
- Feil er `{"code": "...", "message": "..."}` med kodene i `internal/api`

### Web-app (`internal/webapp`, HTML/HTMX, ikke JSON)

All bokhylle-logikk kjøres i prosess via `internal/shelf.Service` mot Postgres; feil er typede sentinel-feil (`shelf.ErrNotFound`, `shelf.ErrInvalidStatus`, …) som web-appen mapper til norske meldinger.

- Skannesiden (`/scan`) har en klientside-logg "Skannet nå": kameraet pauses aldri, hver ny kode får sin egen rad (`scan-item`-partialen) som fylles når oppslaget svarer, og alle skann-endepunktene under svarer med én slik rad. "Legg til automatisk" er standard (huskes i `localStorage`), loggen huskes i `sessionStorage`
- `POST /books/scan` – ISBN fra kamera/manuelt felt → sjekker først om brukeren eier boka (`shelf.GetByISBN`), ellers `GET /v1/lookup` mot oppslags-API-et; preview, eller lagring ved "auto". Ved `not_found` rendres manuelt utfyllingsskjema
- `POST /books/confirm`, `POST /books/manual` (`kilde: manual`) → `shelf.Add` (returnerer eksisterende oppføring ved duplikat)
- `GET /library` (alias `GET /books`), `GET /books/search` (htmx-partial) → `shelf.List` (`PerPage: -1` = alt, brukes av CSV-eksport). Query-parametre: `q`, `field`, `status`, `sort`, `page` – alle bæres videre i paging-URL-en
- `GET|PATCH|DELETE /books/{id}` – `id` er library entry-id, aldri `books.id`. Andres oppføringer gir 404. DELETE svarer 204 + `HX-Redirect: /library` ved htmx-kall, men med `?from=scan` ("Angre" i skanneloggen) svarer den med raden i fjernet-tilstand i stedet
- `GET /covers?url=…` – reléet som gjør at **ingen `<img>` peker på en bokhandel**. Nettleseren spør hyllis, hyllis spør oppslags-API-et, API-et spør kilden. Web-appen ringer aldri ut selv. Feiler noe, svarer den med en nøytral plassholder-SVG og status 200 – et ødelagt bilde midt i bokhylla er verre enn et tomt felt. CSP-en er derfor `img-src 'self'`; legg ikke `https:` tilbake, og pek ikke en mal rett på `cover_url` (bruk `{{cover …}}`)
- `GET /library/export.csv`, `POST /library/import` – CSV-formatet håndteres i web-appen; import (maks 5000) bruker kun data fra fila, ingen oppslag
- `GET /shelves` – hyllesiden: hver hylle tegnet som server-rendret SVG (én `rect` per bokrygg) pluss bøkene som ikke står i noen hylle. `POST /shelves`, `PATCH|DELETE /shelves/{id}`, `POST /shelves/{id}/books` (sett bok bakerst), `DELETE /shelves/{id}/books/{entryId}` (ta ut), `POST /shelves/{id}/books/{entryId}/move` (`dir=left|right`). Alle mutasjonene svarer med hele `shelves-board`-partialen, så siden aldri kommer ut av synk med databasen. Ren HTMX, ingen ny JS

- Alt som ingen rute tar hånd om, uansett metode, svarer med `not_found`-siden og status 404 (`h.notFound`). Rot-ruten er derfor `GET /{$}`, ikke `GET /` – sistnevnte ville fanget hele treet og svart 200 med forsiden på en skrivefeil

#### Admin-siden (`/admin`)

Etterfyllingen (`run-app backfill`) finnes også som en side i web-appen, så den kan kjøres uten at noen har `DATABASE_URL` i hendene (bestemt av bruker 2026-12-16).

- `GET /admin` – skjema med de samme valgene som flaggene: tørrkjøring (standard på), alle bøker (full resynk), stopp etter N, pause mellom oppslag. `POST /admin/backfill` starter, `POST /admin/backfill/stop` avbryter, `GET /admin/backfill` er statusfragmentet siden poller hvert 2. sekund mens det går
- **Hvem slipper inn:** `ADMIN_EMAILS` på `hyllis`-appen, sjekket mot `email`-claimet i det Supabase-signerte tokenet. Variabelen er tom → ingen er admin og alle fire rutene svarer **404** (ikke 403 – siden skal ikke engang se ut til å finnes). Legg ikke inn en rolle eller et flagg brukere kan skaffe seg selv
- **Én kjøring om gangen**, tilstanden ligger i minnet på maskinen som startet den. Kjøringen lever videre etter requesten (`context.WithoutCancel`), men ikke etter en omstart av maskinen – det som allerede er skrevet står, og alt arbeidet er idempotent, så den kan bare startes på nytt
- Siden har ingen egne skriveregler: den kaller `backfill.Run` med `shelf.Service` som både `Books` og `Enricher`, nøyaktig som `main.go` gjør. `backfill.Options.Progress` er callbacken som mater statusfragmentet

Autentisering skjer via Supabase Auth (se eget avsnitt) – ingen egne `/auth/*`-endepunkter i Go-backend.

Viktig prinsipp: oppslag og omslagshenting er de eneste operasjonene som snakker med eksterne tjenester, og begge bor i oppslags-API-et. Alt søk i egen bokhylle skal være rent lokalt mot Postgres og dermed alltid raskt, uavhengig av bibliotekstørrelse.

## Søk og filtrering i eget bibliotek

- Søket kjøres i web-appen mot Postgres (`shelf.pageOf`), aldri i oppslags-API-et.
- Søk er **fuzzy/skrivefeil-tolerant** (`internal/fuzzy`, avhengighetsfri – substring-match per ord med Levenshtein-fallback), ikke eksakt substring-match. Matcher på tittel, forfatter og forlag (`shelf.pageOf`, ett sammenslått felt).
- Feltvelgeren i biblioteket ("Vis kun bøker med …") er **rent kosmetisk utvisning** – den påvirker aldri hva søket matcher på, bare hvilke felt som vises i resultatlisten. Søk og filter er to uavhengige ting; kobl dem ikke sammen igjen.
- Lesestatus-velgeren (`ListOptions.Status`, tom = alle) er derimot et **ekte filter**: den fjerner bøker fra resultatet. En rad uten kjent status teller som `unread` (`shelf.entryStatus`). `Page.Total` er alltid hele biblioteket, `Page.Matches` det filtrerte antallet, så "Viser X av Y" stemmer uansett hvilke filtre som står på
- Resultater sorteres deterministisk (nyeste `created_at` først, ISBN som tiebreak) – viktig i minne-repoet siden Go's map-iterasjon ellers gir tilfeldig rekkefølge.
- **Bøkene hentes i én batch, aldri én og én** (2026-12-17). Alt som lister bøker – forsiden, biblioteket, søket og hyllesiden – går gjennom `shelf.Service.userRows`, som slår opp oppføringene og deretter alle bøkene med `book.Repository.GetByIDs` (`WHERE id IN (...)`). Før dette var det ett `GetByID`-kall per bok, altså én nettverksrundtur per bok mot Supabase-pooleren: 301 spørringer for 300 bøker, mot 2 nå. Gjeninnfør ikke løkka med `GetByID` – `TestListingALibraryTakesOneBookQuery` i `internal/shelf` vokter dette. En oppføring som peker på en bok som ikke finnes hoppes over, som før

## Forsidehilsen

Forsiden (`GET /`) viser en liten, morsom melding på norsk øverst i heroen — en ny hver gang sida lastes.

- Meldingene bor i `internal/quip`: avhengighetsfri og ren, uten database, klokke eller HTTP. `quip.Pick(facts, rnd)` plukker tilfeldig blant kandidatene som passer. Hver kandidat har `when` (når den gjelder) og `weight` (1 = vanlig, 2 = en vi liker å vise, f.eks. klokkeslett-linjene, 3 = sjelden godbit). Nye linjer legges bare til i `candidates` – ingen annen kode trenger å endres
- Fakta-grunnlaget er `quip.Facts`: lokal tid pluss hele biblioteket i tall. Web-appen henter tallene med `shelf.Service.Snapshot` (ett gjennomløp av brukerens rader – gir både "Nylig lagt til" og `shelf.Stats`) og mapper dem i `webapp.quipFacts`. `internal/shelf` kan ingenting om vitser, og `internal/quip` ingenting om bokhyller
- **Ikke-innloggede ser kun klokke- og kalenderlinjer.** Alt som nevner "hylla di" ligger bak `Facts.LoggedIn` (helper-en `shelf(...)` i `quip`), og faktaene hentes aldri for en besøkende uten sesjon. Samme fallback brukes hvis databasen feiler – da er det bedre med en nøytral linje enn "hylla er tom"
- Klokkeslett og måned tolkes i **Europe/Oslo** (`internal/webapp/clock.go`), ikke UTC – 23:30 i Oslo er "late night reading". Derfor importerer den fila `time/tzdata`: distroless-imaget har ingen `/usr/share/zoneinfo`, og uten embedding ville tidssonen falt tilbake til UTC
- **Navnet kommer fra tokenet, ikke fra databasen** (2026-12-17). «Hei, <navn>!» leses av `auth.Claims.DisplayName()` – Supabase legger `user_metadata` i selve access-tokenet, som allerede er verifisert – så forsiden koster ett databasekall (`Snapshot`), ikke to. `shelf.Service.Profile` finnes fortsatt og speiles ved innlogging, men forsiden skal ikke kalle den. Har brukeren aldri valgt navn, er hilsenen borte; e-postadressen er ingen hilsen
- Det er alltid minst én linje som passer (`fallback_shelf`), så forsiden står aldri uten hilsen

## Hylledesign

Målet er å kunne arrangere bøkene så hylla blir fin å se på – farge- og høydevariasjon, sjangerblokker – ikke bare å registrere hvor de står.

- **Geometri** (`internal/book/dimensions.go`): `SpineMM()` er estimert fra sidetallet (≈0,055 mm per side + 3 mm perm, 6 mm for innbundet/kartonert, klemt til 8–70 mm). `HeightMM()` slår opp innbindingen i `formatHeightMM` (pocket 180, heftet 205, spiral 210, fleksibind 215, kartonert 220, innbundet 230 mm); uten kjent innbinding brukes `DefaultHeightMM` (210). Dikt ikke opp høydevariasjon for bøker uten innbinding – et flatt parti skal bety «vi vet ikke», ikke noe annet
- **Innbinding, bakside og kategorier kommer fra ARK** (`internal/lookup/ark.go`), som er den eneste kilden som har dem: `formats` (`Pocket`/`Heftet`/`Innbundet`, normalisert i `internal/book/format.go`), `images` (`default-*` er forsiden, `backcover-*` baksiden – ca. 60 % av bøkene har den, og ingen har ryggbilde) og `groups` (kategoritreet, flatet ut bredest først; roten «Bøker» droppes, og navn på samme dybde sorteres alfabetisk fordi ARK returnerer dem i tilfeldig rekkefølge). Kategoriene lagres som ARKs egne ord – kartlegging til «sjanger» hører hjemme der hyller arrangeres, ikke i oppslaget
- **Farge:** implementert 2026-12-16. `internal/palette` (avhengighetsfri, ingen I/O) tar et bilde og gir opptil 5 dominantfarger som `#rrggbb`. `internal/lookup` henter forside og bakside parallelt etter at vinneren er merget (`Colorist`/`HTTPColorist`, `lookup.WithColorist`), gjennom `internal/safefetch`, med eget budsjett (`defaultColorBudget`, 3 s) og 4 MiB-tak per bilde; feiler det, mister boka fargene og ingenting annet. Cache-versjonen er bumpet `isbn:v4:` → `isbn:v5:`. Lagres i `books.cover_colors` / `books.back_cover_colors` (`text[]`, migrasjon `000017`), berikes som alle andre felt, og valideres med `palette.Valid` i `shelf.cleanColors` når de kommer tilbake gjennom skjemaet
  - **Rekkefølgen er areal, ikke iøynefallenhet.** En barnebok full av små oransje løv mot en stor grå gate kommer tilbake med grått først og oransje sist – begge er i lista, men å vekte den mettede farga over den matte er en vurdering av hvordan en hylle skal se ut, og hører hjemme i arrangeringen. Les aldri første element som «bokas farge»
  - **Fargene er ikke i `Book.Incomplete()`.** De kommer fra et bilde, ikke fra en kilde, så en skanning skal ikke slå opp ni kilder for dem. `internal/backfill` har sin egen regel (`worthALookup`) som plukker opp rader som har bilde, men ikke farger. Et oppslag der bildet ikke lot seg lese caches aldri for godt (`Service.colorsPending`), så en vert som var nede får en ny sjanse
- **Ryggfargen er ikke omslagsfargen** (bestemt av bruker 2026-12-16, og det motsatte av det som sto her før). Utgangspunktet er at ryggen *ikke* har samme farge som forsiden eller baksiden – veldig mange rygger er hvite, svarte eller forlagets egen farge selv om omslaget er fargesprakende, og ingen kilde har ryggbilde (ARK har kun `default-*` og `backcover-*`). Omslagsfargene skal derfor brukes, men aldri *vises* som om de var ryggen: ikke mal bokryggen i SVG-en med en farge hentet fra forsida. Bruk dem som signal i arrangeringen – at to naboer har like omslag er fortsatt noe å vite – og la ryggen i tegningen være nøytral til vi faktisk har et ryggbilde å lese farge fra. At forside og bakside er enige betyr bare at omslaget er ett trykk, ikke at ryggen følger med
- **Arrangering:** ikke implementert. Tanken er en avhengighetsfri `internal/arrange` med en scorefunksjon (fargeflyt, silhuett, straff for naboer som er både like i farge og like høye, sjangersamhold) framfor én fast sortering

## Frontend-regler

- **HTMX + Go**: server-rendrer HTML-fragmenter fra Go, HTMX håndterer partial page updates. Ikke introduser React/Vue eller lignende SPA-rammeverk.
- Strekkodeskanning: `html5-qrcode` begrenset til EAN-13 (`internal/web/static/js/scanner.js`). Skanning skjer client-side i vanlig JS (dette er det ene unntaket fra "ingen egen JS-frontend" – strekkodelesing krever kamera-tilgang i nettleseren)
- **Alle skript serveres fra vår egen origin.** htmx og html5-qrcode ligger under `internal/web/static/js` og embedes i binæren; `scripts/vendor-js.sh` henter dem på nytt fra npm-registeret og sjekker SHA-512-en npm har publisert før den pakker ut. CSP-en er derfor `script-src 'self'` – legg ikke inn en CDN igjen, verken i en mal eller i CSP-en
- ISBN-strekkoden er standard EAN-13 – ikke bygg egen bok-spesifikk dekodingslogikk
- Vis lasteindikator ved skann/legg-til (kan ta et par hundre ms ved cache-miss mot eksterne API-er) – bruk HTMX sin innebygde loading-indicator-støtte (`hx-indicator`)
- **Navigasjon er boostet** (`hx-boost`, 2026-12-17): header-en, bokkortene i `book-grid` og «Tilbake til biblioteket» swapper `<body>` i stedet for å laste dokumentet på nytt. Fordi målet er `<body>`, må et boostet kall ha *hele* dokumentet: `web.Renderer.PageWithStatus` svarer derfor med layouten når `HX-Boosted` er satt, og med bare sideinnholdet for et vanlig `HX-Request`. **Det samme gjelder et history-restore-kall** (`HX-History-Restore-Request`, 2026-12-17): trykker du Tilbake eller Fram og htmx ikke har siden i sin egen cache (localStorage, ti sider), henter den den fra serveren og swapper svaret inn i `<body>` akkurat som et boostet kall – men uten `HX-Boosted`, og med `HX-Request` satt. Besvares det med et fragment, kommer siden tilbake uten header og med forrige sides `<title>` stående i fanen. Begge går gjennom `wantsWholeDocument`; rør ikke den sjekken uten å teste både et boostet klikk og et Tilbake-trykk med tom history-cache i nettleseren (`TestBodySwappingRequestsGetTheWholeDocument` vokter den)
- **Skannesiden er med vilje utenfor boostingen.** Kameraet startes når siden lastes og stoppes på `pagehide`, og ingen av delene skjer ved en body-swap, så et boostet klikk ut av `/scan` ville latt kameraet stå på. Derfor har lenken inn `hx-boost="false"`, og header-en boostes ikke i det hele tatt mens du er der (`isActive .Path "/scan"` i `layout.html`). Legg ikke boosting på `/scan`-lenker, og legg den ikke på `<body>`: CSV-importen og innloggingsskjemaene skal postes av nettleseren selv
- Kamera krever HTTPS
- **Delingskortet** (`og:image`) er `internal/web/static/og.png`, 1200×630. Kilden er `scripts/og-card.html` og `scripts/og-image.sh` rendrer den på nytt med headless Chrome – rør ikke PNG-en direkte. Det må være et rasterbilde: ingen av plattformene som viser lenkeforhåndsvisninger rendrer SVG. `og:image`, `og:url` og `canonical` bygges av forespørselens egen vert (`web.requestOrigin`), ikke av et konfigurert domene, så lenker fra hyllis.no, fly.dev-adressen og en laptop forhåndsvises alle riktig
- Hylletegningen er server-rendret SVG i millimeter: `book.Book`s `HeightMM`/`SpineMM` er SVG-ens brukerenheter, så `viewBox` gjør all skaleringen og malen trenger ingen regning. Ingen klientside-tegning. Alle hyllene på siden tegnes med samme `viewBox`-høyde (høyeste bok på hele siden, minst `DefaultHeightMM`) – de rendres med samme CSS-høyde, så ulik `viewBox` ville strukket en pocket-hylle til å se like høy ut som en med innbundne

## Miljøvariabler

Secrets i Fly.io, fordelt på de to appene – ingen av dem skal ha den andres:

- **`hyllis` (web):** `DATABASE_URL` (Supabase Postgres), `SUPABASE_URL` / `SUPABASE_ANON_KEY` (login/refresh/JWKS), `ADMIN_EMAILS` (kommaseparert liste over e-postadresser som slipper inn på `/admin`; uten den finnes ikke siden for noen). `API_URL` står som vanlig env i `fly.toml`. Skal **ikke** ha `REDIS_URL`, `GOOGLE_BOOKS_API_KEY`, `BOKTYVEN_API_KEY` eller `SUPABASE_SERVICE_ROLE_KEY`
- **`hyllis-api` (oppslag):** `REDIS_URL` (Fly Redis/Upstash), `GOOGLE_BOOKS_API_KEY` (server-side kun), `BOKTYVEN_API_KEY` (token til Boktyven-API-et; valgfri, uten den hoppes Boktyven over). Skal **ikke** ha `DATABASE_URL` eller Supabase-secrets
- `PORT` (web 8080, API 8081), og i kombinert lokal modus `API_PORT` (default 8081, kun loopback)

### Lokal utvikling

`main.go` kaller `godotenv.Load()` først i `main()` for å lese en lokal `.env`-fil – rent utviklingsverktøy, feiler stille (ignorert error) hvis filen ikke finnes, så Docker/Fly (som injiserer ekte env-vars) er upåvirket. Uten argument kjører `go run .` både API (127.0.0.1:8081) og web (8080) i samme prosess. Mangler `DATABASE_URL`/`REDIS_URL` lokalt (kombinert modus), faller hhv. web-appen tilbake til in-memory repoer og API-et til `lookup.NoopCache` i stedet for å feile ved oppstart.

Repo-testene i `internal/db` kjører normalt mot en Postgres-testcontainer. Uten Docker (f.eks. en sky-session) kan `TEST_DATABASE_URL` peke på en kjørende Postgres i stedet – hvert `startPostgres`-kall lager da sin egen engangsdatabase der og dropper den etterpå.

**⚠️ Sikkerhet:** `.env` skal aldri committes med ekte secrets. Sjekk `git status`/`git ls-files` før du rører denne filen – den har historisk vært git-tracked med ekte Redis- og Supabase-credentials i working tree. Hvis den er tracked: foreslå `git rm --cached .env` + commit, og flagg for bruker at eksponerte credentials bør roteres. Gjør ikke dette selv uten explisitt bekreftelse fra bruker – det er destruktivt/uigjenkallelig nok til å kreve godkjenning.

## Driftsnotater

- CI (`.github/workflows/ci.yml`) kjører på hver pull request og på push til `main`: `gofmt -l`, `go build`, `go vet` og hele testsuiten. `internal/db`-testene får en Postgres **service container** via `TEST_DATABASE_URL` i stedet for testcontainers – den kjører allerede når jobben starter, så suiten slipper å dra et image. Actions pinnes til full commit-SHA, som i de andre workflowene
- Deploy (`.github/workflows/fly-deploy.yml`) kjører oppslags-API-et først (`fly.api.toml`, offentlige IP-er), så web-appen (`fly.toml`, eier DB og migrasjoner). Rekkefølgen er trygg fordi API-et tar imot kall både med og uten token. Hver app har sitt eget app-scopede deploy-token som GitHub-secret: `FLY_API_TOKEN_API` (hyllis-api) og `FLY_API_TOKEN` (hyllis)
- Ingen av appene har lokal persistent state – all data i Postgres/Redis, så appen kan restartes/skaleres fritt
- Ingen Fly Volume nødvendig
- **Regioner:** web-appen kjører i `arn` (Stockholm), oppslags-API-et i `ams`. Det er ikke en forglemmelse: Supabase-prosjektet ligger i Stockholm, og web-appen leser Postgres på hver sidevisning, så hver rundtur koster ~1–2 ms derfra mot ~20–25 ms fra Amsterdam – og Stockholm er dessuten nærmere norske lesere. API-et ligger igjen hos Redis-en sin; flytter du det, må cachen flyttes med, ellers betaler hvert cache-treff hoppet dette var ment å fjerne. `primary_region` styrer kun hvor *nye* maskiner opprettes – en kjørende maskin flyttes med `fly machine clone --region <reg>` og `fly machine destroy` på den gamle
- `DATABASE_URL` peker til ekstern Supabase-instans