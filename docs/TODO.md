# TODO — the open work

One line per item, in the domain order of [PLAN.md](PLAN.md). A line states the want and
**what will prove it**; anything longer belongs in the plan or in
[FINDINGS.md](FINDINGS.md). History lives in [ARCHIVE-2026-12.md](ARCHIVE-2026-12.md).

**Switching a live Synapse over** is a runbook, not a queue: [SWITCHOVER.md](SWITCHOVER.md) is the
measured plan for replacing the Synapse on `host.example.org` (and its JWT service) with a second Lattice
instance answering `matrix.example.org` — 6 local accounts (`operator`, `family-a`, `max`, `family-b`,
`bot-a`, `bot-b`), 36 rooms, 260 current state events, 59 devices, 264 MB of SQLite, 4.5 GB of media
that does not come, no `password_config` so the imported hashes carry an empty pepper, no
appservices so no bridges lost. Its section 6 is the list of decisions for the operator — `@bot-b`
in or out, `-sessions` yes or no, how long Synapse stays present, what happens to the media, which
release tag goes in — and none of those are code.

- **TY-1** A typing indicator that timed out was never taken back - **gedaan, live in v0.2.55** (2026-12-07).
  Bewijs in de pijp: `tests/compat/history_test.go` dwingt af dat een client die iemand zag typen daarna een
  `m.typing` met `typing: false` en een lege lijst moet krijgen (rood gezien: "the expiry sweep took down 0"), en
  `tests/federation/outbox_test.go` dat een peer het hoort én dat een vreemd account niet namens zijn server wordt
  aangekondigd (rood gezien bij het weghalen van het domeinbewaken: "queued 1 federation item(s) for a foreign
  user's expired typing, want 0"). Veldbewijs op `matrix.example.org`: twee wegwerp-accounts in een privé-kamer, a
  typt met `timeout: 3000`, b synct en ziet het bord (token opgeschoven), daarna 4,5 s wachten zonder dat de client
  iets stuurt, en de volgende `/sync` van b bevat een `m.typing` met `typing: false` en geen `user_ids`. De
  accounts zijn daarna gedeactiveerd; hun naam blijft bezet, zoals hoort.
## State of things (measured 2026-12-09)

| | |
| --- | --- |
| Live | **`Lattice/0.2.67` on `matrix.example.org`** (uitgerold 2026-12-12 08:29 UTC; rollback-beeld `bfc7fe785205` = 0.2.66, daarvóór `9dccd392c36f` = 0.2.65 en `69bf38a416fa` = 0.2.63; dit beeld = `e1c3cbb6a5ac`) — **de naam van een geclaimde prekey is gerepareerd en live bewezen**: een claim op een rij uit de import (`AAAAAA…`) komt nu de deur uit als `signed_curve25519:AAAAAAAAABc` met `key` en `signatures`, dus een peer leest zijn algoritme uit de naam en opent een Olm-sessie (daarvoor: `m.room_key.withheld` / `m.no_olm` naar twaalf apparaten en uren "Unable to decrypt" in een `peer.example.org`-kamer — FINDINGS). Deze release brengt ook de publicatieregel (`visibility` is een eigen besluit, niet de join-regel). Daarnaast live en gemeten: presence (11 inkomende rijen van `peer.example.org`, 2 eigen accounts aan peers verteld), de eigen stip in de eigen `/sync`, `403` voor ongetekende en vreemde presence-vragen, en `"presence":{"events":[]}` op de draad. Daarvóór: previews aan en `401 M_MISSING_TOKEN` op `/_matrix/media/v3/preview_url` |
 project's own instance was decommissioned on 2026-12-07 (test data, archived under `~/switch`). It
 carries the three refusals the fuzz targets earned - an event citing an empty event id is refused
 rather than reaching its callers as a parent nobody can be asked about; a peer's declared media type
 can no longer carry a header line into our response and our media row; a sliding-sync window beginning
 past the end of a list selects nothing instead of handing back the last room as a new page - and
 before them the sync window that counts only what its reader is allowed to see, `GET /event/{eventId}`
 at both prefixes, `/context` and `/messages` at `/v1`, the typing sweep, the self-healing stream
 counter and `media-unspool -vacuum`. Rolled out 2026-12-10 at image `064cff0470ef` (revision
 `96ca1fc`), rollback image `e2876867ed45` (0.2.58); after the restart 10 events in 10 minutes,
 `integrity_check` ok, zero heavy log lines, 675 pieces of content / 277 MB, queue 1 088 of which
 1 082 for one unreachable peer. Content left the database on 2026-12-07 and the file was vacuumed twice
 since (11 046 912 → 10 149 888, then 80 310 272 → 79 503 360 bytes after the content and history
 import), `freelist_count` 0; sampled downloads byte-equal against the row's `sha256`,
 `media-unspool -report` answers "0 piece(s)"; the database measured 89 001 984 bytes on 2026-12-09.
 Rolling out needs `podman-compose up -d --force-recreate <instantie>`: neither `restart` nor `up -d`
 picks up a pulled image under the same `:latest` name (FINDINGS 2026-12-08) |
| `main` | alles staat live — de twee opvolgers van vandaag zijn **0.2.63** (herhaal ook een account dat "afwezig" zegt; de eerste versie filterde op `online`, dus kieperde elke peer het eigen account van de operator na een halfuur om naar `offline`, een woord dat diens eigen server nooit zei — Synapse herhaalt alle staten behalve offline, gemeten in `handlers/presence.py`) en **0.2.64** (een rij ouder dan de kolom heeft `federated_ms = NULL` en werd overgeslagen, tweede keer dat een migratiekolom dit doet — FINDINGS). Beide zijn gezien rood vóór groen: `TestAnAccountMarkedAwayIsRepeatedToo`, `TestAnAccountFromBeforeTheColumnIsRepeatedToo` |
 fuzz invariant that went red on a docs-only commit (a refusal quoting a client's own list name
 (`%!`) is not a formatting accident, pinned by `TestARefusalNamesTheListTheClientChose`).
 `TestRemotePresence` came off the fed block list for
 the run that proves it — `TestRemotePresence` **green**, federation 78 of 78. Findings: FINDINGS 2026-12-12 (vijf entries) |
| `matrix.example.org` | **switched over** (2026-12-06, from 15:24 UTC): the name answers from `lattice-homeserver` behind podman NAT on `127.0.0.1:8010`, Synapse is stopped but present and still answers its admin port 8101. Five accounts imported with `-sessions`, so nobody logged in again: 22 devices, 56 keys, 1 501 account-data rows, 1 key backup, 27 pushers, 26 sessions, 173 rooms / 278 memberships; `-verify` 70 questions, 0 not ok. `@bot-b` stayed behind on purpose. Runbook and the repairs it needed: [SWITCHOVER.md](SWITCHOVER.md) §12–13; and on 2026-12-07 its **content and conversation** arrived: 606 media files (248.3 MB) under the ids the old server issued and 18 815 events (26.5 MB) of 90 days into 15 rooms (320 already here, 37 redacted, 1 redaction whose event stayed outside the window). `/data/media` holds 619 files; behind: 2 288 rows whose file was gone from the old store, 451 older than the window, 26 url_cache previews |
| Own tests | **609** (590 in `tests/`, 19 in `internal/`), 2 skipped on purpose (the MSC3023 expectations); RT-8's skip came off 2026-12-17, see below |
| Complement | pinned `e3fcff1`; advisory run on `abc3809` (48786700398, 2026-12-12): **client API 92 green / 0 red / 2 skipped of 94 asked**, **federation 78/0 of 78** — three presence names came off the lists since the day began and all three passed, `TestPresence`, `TestPresenceSyncDifferentRooms`, `TestRemotePresence`; block lists **14 + 13**, nothing red outside them. Full compliance run at `b5c5dda`: 89/15/2 of 106 and 77/14 of 91 |
| Known flake | `tests/federation/keys_test.go` device-list family — lost twice in CI on docs-only commits, green on rerun; caused by **FE-1** below, not by the test |

## House rules that survive a rewrite

1. A fix is done when an assertion was **seen red before the change and green after it**;
   the reason goes above the assertion, never a loosened expectation.
2. Fixes go to `main` and ship together in one release; individual fixes are not tagged.
3. Complement is not a push gate (cost). Run it by hand before a release; a run with zero
   results is a failure, not a pass.
4. A route's existence is proven by an unsigned request: 401 `M_UNAUTHORIZED` means the
   route is registered, 404 `M_UNRECOGNIZED` means it is not.
5. A parameter's name is part of the contract — `since` vs `v`, `omit_members` vs
   `partial_state`, `m.call#ROOM` vs `m.call#room` each cost a bug this month.

---

## Identity and devices

* [ ] **ID-1 — Verify a device key's own signature on `/keys/upload`.** Today the shape is
      checked, not the signature: an account can publish keys it did not sign. *Proof:* a
      compat test uploads a mis-signed object and expects `M_INVALID_PARAM`, and the
      cross-signing tests still pass for correctly signed keys.
* [ ] **ID-2 — Verify the key server's signature over a peer's `keys/query` answer.** What
      is checked today is self-signature only, so a peer's word about its users' devices is
      taken on trust. *Proof:* a federation test signs the answer with a wrong key and
      expects the result refused.
* [ ] **ID-3 — Answer a key query about *this* server's own name from the local keyring.**
      Asked by a peer that includes our own name in a `notary` list. *Proof:* a federation
      test queries our own server name and gets our own signed answer.
* [ ] **ID-4 — MSC4508 scope memory:** a room that re-enters a list's range owes the client
      its current list state, not a stale one. *Proof:* existing sliding-sync list tests
      extended with a leave-and-return.
* [ ] **ID-5 — MSC3391 `DELETE` on account data**, and `m.fully_marked` where it is still
      missing. *Proof:* compat tests per endpoint.

## Rooms and state

* [ ] **RM-1 — Room-version upgrade that carries the state across** (the reference
      implementation passes the state; we do not) and `TestPushRuleRoomUpgrade` — a push
      rule naming a room by alias should follow it through an upgrade (MSC2313).
      *Proof:* both Complement names plus an own test that reads state after the upgrade.
* [ ] **RM-2 — Decide what an upgraded room may do afterwards:** nothing on the path that
      accepts an event reads a tombstone today.
* [ ] **RM-3 — Restricted joins: verify the authorising server's signature** rather than
      trusting the claim in `m.room.member`. *Proof:* a federation test that forges the
      authorising event.
* [ ] **RM-4 — `TestRoomForget`, `TestRoomDeleteAlias`** — the two room-lifecycle names
      still red in the block list.

## Reading a room, and the past

* [ ] **RD-1 — Honour `m.ignored_user_list` where history is read:** `/messages`,
      `/context`, `/search`, `/relations` and the sliding-sync window. The expectations are
      already written and skipped in `tests/compat/ignored_reads_test.go`, every assertion
      seen red. *Proof:* un-skip them green; MSC3023 also requires state events of an
      ignored user to still be sent.
* [ ] **RD-2 — MSC2675 as-of reads are not applied to `/threads`, `/members?at=` or
      `/state/{eventId}`.** *Proof:* the existing as-of tests, extended to those three.
* [ ] **RD-3 — `TestJumpToDateEndpoint`:** `timestamp_to_event` should walk the graph, not
      stream positions. *Proof:* that Complement name green.
* [ ] **RD-4 — A real search index** — full text with stemming, and a rank that is not a
      word count. *Proof:* `TestSearchPagination` and a stemming case.
* [ ] **RD-5 — As-of state costs one lookup per key**; the complete answer is resolution
      over the event's ancestry, or per-event snapshots.
* [ ] **RD-6 — Lazy loading is recomputed per response** instead of remembered per device.

## Sync
* [x] **LI-1 - `limited` said "gap" for events this reader may never see.** **gedaan, live in v0.2.57/58** (2026-12-09).
    A timeline window now holds `limit` events *this reader is allowed to see*: the read takes fifty
    rows more than the window, the filters (ignore list, MSC2675 gate, the filter's own types and
    senders) run over that page, and only what is left after them is counted against the window.
    `Service.joinedRoomSync` and `tests/compat/timelinegap_test.go`, each half seen red before it was
    green: an ignored sender used to produce `"events":[],"limited":true` - an empty timeline calling
    itself incomplete - and five events from an ignored sender used to crowd a two-event window into
    claiming a hole. What remains is the honest case, shared with Synapse: when a room writes more
    *visible* events than the window holds, the flag is true, matrix-js-sdk looks for one delivered
    event it already holds, and finding none calls `resetLiveTimeline` - so a sender whose own event
    was the oldest of a busy burst still sees the room rebuild. Their `/context` now answers on `/v1`
    as well, which is where that rebuild was dying with `M_UNRECOGNIZED`. Proof: sync a room whose
    window ran out and read the client log for `Already have event … - not resetting`.

* [ ] **SY-1 — `TestSync`:** the remaining deviation is state events appearing where the filter
      says they should not. Presence was the other one and is gone: `/sync` now carries
      `m.presence`, which is what the two names below going green will show.
      *Proof:* that name green in a hand-run.
* [ ] **SY-2 — `TestSyncTimelineGap`.**
* [ ] **SY-3 — `state_after` on `/sync`**, and the top-level `org.matrix.msc3814.e2ee` section
      filled or removed rather than left empty. The `presence` half of this line is done —
      it is filled with the transitions of the people who share a room with the reader.
* [x] **PR-1 — De groene bolletjes weer laten werken** — **gedaan, live in v0.2.61**
      (2026-12-12). Het veld bestond en deed niets: `/sync` vulde `Presence` nooit, en
      matrix-js-sdk heeft geen presence-polling meer (geen `src/presence.ts`, geen
      `getUserPresence`), dus een webclient die ooit een stip heeft geschilderd houdt die.
      Gebouwd: een `/sync` draagt `m.presence` voor de mensen die een kamer delen, alleen bij
      een overgang, met de drie tijden van Synapse (online 60 s, unavailable 5 min); een
      eigen uitspraak (`PUT /presence`, `set_presence`) mag het antwoord verlagen en nooit
      verhogen en wordt vanzelf ingehaald door activiteit; een sweep van twee seconden
      schrijft wat de klok verandert; en lezen is géén activiteit — Synapse meet aanwezigheid
      bij het syncen, niet bij het lezen, en anders zet een client die zijn eigen profiel
      opvroeg zijn eigen "afwezig" per verzoek op online (gemeten: één account in dit huis kon
      niet meer weg blijven van zijn eigen kamerlijst). Bewijs: `tests/compat/presence_test.go`
      — activiteit zet de stip aan zonder knop (rood gezien: "bob never learned anything about
      alice", omdat "wat gemeld was" uit dezelfde twee getallen werd teruggedoofd als het
          heden, dus een wegtikken leek geen verandering; de kolom `announced` lost het op),
      een venster voorbij de eigen melding herhaalt niets, een vreemde met een token ziet niemand,
      `set_presence=offline` maakt niemand online, en een handgezet "afwevig" houdt tot er
      gewerkt wordt.
      *Veldbewijs* — de twee Complement-namen die hierop wachtten zijn uit de blokkeerlijst
      gehaald en draaiden mee in de advisory-run op deze commit (run 48770812341, 2026-12-12):
      `PASS TestPresence` en `PASS TestPresenceSyncDifferentRooms`; de suites eindigden
      **csapi 92 groen / 0 rood / 2 overgeslagen van 94 gevraagde** en **fed 77 / 0 van 77**.
      Veldbewijs op `matrix.example.org` in dezelfde release (rij "Live" bovenaan).
      Navraag dezelfde middag: de bolletjes van de andere server werkten, het **eigen** bolletje
      van de operator kleurde niet. De publieksregel was "de andere mensen in mijn kamers"
      (`CoResidents` somde `user_id <> ?`), terwijl Synapse' zichtbaarheidsregel de kamers van
      waarnemer en waargenomene snijdt — en een persoon deelt zijn kamers met zichzelf. Een client
      die zijn eigen stip wil schilderen had dus niets in zijn eigen sync om uit te schilderen. De
      lezer staat nu zelf in de lijst; `TestASyncTellsAPersonWhatTheyThemselvesAre` was rood gezien
      ("@alice never learned anything about @alice"). Wat wij over hem wisten was intussen juist en
      aan de peers verteld (`announced = online`, `federated_ms` gevuld), dus dit was de enige
      ontbrekende kant — en de overgang telt voor hem zoals voor iedereen: je eigen activiteit wordt
      bij élke sync genoteerd, dus een repeat die elke ronde meegaat zou een long-poll nooit laten
      wachten; de test eist daarom ook "de tweede sync zegt niets meer".
      Restant: `TestRemotePresence` (fed) — dat is PR-2 hieronder.
* [x] **PR-2 — Presence over federation** — **live in 0.2.64** (gebouwd, getagd en uitgerold
      2026-12-12), naar aanleiding van de melding van een peer dat de bolletjes in een federated
      kamer niet werkten. Klopte:
      `m.presence` werd aangenomen en weggegooid en nooit outward gestuurd.
      Nu: een overgang of een uitspraak gaat als `push`-EDU naar elke server die een kamer deelt
      (`get_interested_remotes`-regel van Synapse), een server die een kamer **binnenkomt** krijgt
      meteen wie er al is — anders heeft een persoon die al online was niets meer te melden en
      blijft daar grijs tot hij iets doet —, een peer die 25 min niets herhaalt krijgt de herhaling
      en een verhaal dat 30 min zwijgt is hier voorbij (`FEDERATION_PING_INTERVAL` /
      `FEDERATION_TIMEOUT`, gemeten in Synapse' eigen handler), en inkomend geldt: alleen de server
      van het account zelf spreekt, een staat is een van de drie, en één EDU zegt maximaal 250
      dingen (Synapse stuurt er 50 per EDU; een peer die met tienduizend beweringen aankomt
      schrijft hier niets). Buitenland rijen worden lokaal beëindigd en **nooit** doorgezonden —
      dit server heeft ze niet gezien.
      Bewijs: `tests/federation/presence_test.go` — vijf tests: overgang én uitspraak die de grens
      overgaan (met statusbericht), de laat-erbij-komende server, de vervalsing die wordt geweigerd
      (andermans account, ons eigen account, een onbekende staat) plus het bewijs dat een inkomend
      verhaal hier niet opnieuw uitgaat, de stilte die een antwoord beëindigt, en de herhaling van
      een account dat online blijft — die laatste is op de ontvangende kant assertie geworden, want
      "iets gequeued" bewijst niets als het de grens niet haalt (rood gezien: `queuedPayload` was
      leeg terwijl de herhaling al bezorgd was). En de naam
      zelf: `TestRemotePresence` van de blokkeerlijst af en **groen in de run op deze commit**
      (48786700398, 2026-12-12): **fed 78 groen / 0 rood van 78 gevraagde**, csapi 92/0/2 van 94.
      Bewijs buiten de suite, op de levende server gemeten: binnen twee minuten na de uitrol
      stonden er acht inkomende rijen van `peer.example.org` — zeven `online`, één `offline` —
      elk bewaard als hún woord en **geen enkel** doorgezonden (`federated_ms = 0`), en twee eigen
      accounts (met 5 resp. 1 kamer op een ander domein) waren aan die peers verteld. Uitgaand
      staan er nog vier `m.presence`-EDUs in de wachtrij, voor de vier bestemmingen die geen
      verbinding geven: dat is FL-1, niet PR-2.
* [ ] **PR-2b — Een lege presence-sectie is een lege lijst, geen `null`** — **op main, nog niet live**
      (2026-12-12, gevonden bij het live-bewijs van de eigen-stip-fix: de tweede sync droeg
      `"presence":{"events":null}`). De specificatie noemt `events` een array en Synapse stuurt `[]`;
      matrix-js-sdk bewaakt met `Array.isArray(data.presence?.events)` en **loopt dan om `null` heen**
      — precies de klasse stilte die het huis een keer op grijze stippen zette (`unread_notifications`,
      v0.2.56). Onschadelijk zolang er niets te melden is, duur zodra een cliënt `"geen antwoord"` en
      `"niets te melden"` gelijk gaat lezen. `mustSeeNoPresence` checkt de vorm nu in de **bytes**
      (in Go zijn `null` en `[]` beide lengte nul, dus daar was dit onzichtbaar): rood gezien met
      `"presence":{"events":null}` in de output.
* [x] **PR-2c — De enqueteur van presence deelt een kamer of zwijgt** — **op main, nog niet live**
      (2026-12-12). `GET /presence/{userId}/status` was deuren-techniek al achter een token gezet
      (P2), maar antwoordde over élk lokaal account aan élke ingelogde vrager: een
      wie-is-thuis-lijst met een opsombonus, bruikbaar voor de eerste bot die een uitnodiging
      krijgt. Synapse vraagt hier zijn `is_visible` — dezelfde kamersnede die de stream gebruikt —
      en antwoordt `403 "You are not allowed to see their presence"`. De twee deuren kunnen nu niet
      meer verschillen: dezelfde `CoResidents`-snede, een eigen vraag over jezelf wordt nooit
      geweigerd, en een onbekende naam blijft 404 vóór de zichtbaarheidscheck (een naam die op geen
      iemand antwoordt is geen persoon waarvan de zichtbaarheid ter discussie staat, en de directory
      noemt de accounts van dit huis al aan elk lid). Rood gezien: `200
      {"presence":"online","last_active_ago":0}` voor een vreemde. Het oude `TestPresence` deelde
      géén kamer en moest dus op de klok: deelnemen is activiteit, dus de ledig-check laat de klok
      negen minuten draaien — en het lezen van andermans presence blijft géén activiteit.
* [x] **OPS-5 — Publicatie van een kamer is een eigen besluit** — **op main, nog niet live**
      (2026-12-12, vonden wij toen wij bij het bijwerken van de README de levende kamerdirectory
      lazen: dertien proefkamers, netjes ongepubliceerd bedoeld, keurig openbaar te zien).
      `CreateRoom` liet `visibility` op `public` vallen zodra de join-rule `public` werd — en die
      wordt dat al zonder enige preset — dus een `POST /createRoom` met alleen een naam zette de
      kamer in de directory. Synapse publiceert uitsluitend op het expliciete `visibility:
      "public"`-veld van het create-verzoek (Element stuurt het bij "Anyone can find and join").
      Nu: publiceren kost een besluit, een onbekende waarde is 400 vóór de kamer er is, en
      `TestAPublicChatPresetIsNotPublishedToTheDirectory` dekt de drie vormen (rood gezien met
      `"name":"just joinable, not advertised"` in de chunk). Twee oudere tests moesten het hardop
      gaan vragen — `TestCreateRoom` en de federatieve directory-tests verwachtten publicatie zonder
      erom te vragen, dus de aanname van de server stond in de tests geschreven.
* [x] **KE-9 — Een geclaimde prekey krijgt zijn algoritme in de naam** — **live in 0.2.67**
      (2026-12-12 08:29 UTC, bewezen op de draaiende server: `AAAAAA…` → `signed_curve25519:AAAAAAAAABc`). `/keys/claim` beantwoordde met `key.KeyID` zoals het in onze
      kolom stond; een rij uit `import-synapse` draagt daar Synapse's kale `AAAAAA`, terwijl de
      cliënt uit de naam zijn algoritme leest. Volg: geen Olm-sessie, `m.room_key.withheld` /
      `m.no_olm` naar álle apparaten van het slachtoffer, en uren "Unable to decrypt" in een
      federated kamer. `claimedKeyName` schrijft het volledige `algoritme:id` uit de rij-eigen
      kolom; `TestAClaimedOneTimeKeyIsNamedTheWayTheClientUploadedIt` rood gezien op precies de
      import-vorm. FINDINGS heeft de keten, de tijden en de twaalf withheld-rijen.
      *De gemengde apparatenlijst bestond niet:* een kruiscontrole met de `devices`-tabel gaf 0 van
      de 12 withheld-koppelingen fout - tien rijen op de tien apparaten van het ene account, twee op
      de twee apparaten van het bot-account in dezelfde kamer. Het federation-pad van `/keys/query`
      had géén federatietest en heeft er nu twee: `TestOneBatchOfToDeviceMessagesKeepsEachUserWith-
      ItsOwnDevices` en `TestAKeyQuestionAboutTwoUsersOfOneServerKeepsThemApart`, beide rood gezien
      door de verwarring in te bouwen (`target_id` weg uit de leesvraag; de lijst op `userIDs[0]`
      nesten in plaats van op `key.UserID`).
      *Restant, drie stukken die nu pas zichtbaar werden:* (a) foreign `to_devices`-rijen worden
      nooit opgeruimd (`Prune` wil een per-apparaat-watermerk dat er niet is; 53 rijen, oudste
      2026-12-11), (b) wij melden geen `deposited_one_time_keys` in `/sync` terwijl Synapse dat wel
      doet — een cliënt ziet alleen zijn telling en niet welke sleutels er weg zijn, en
      (c) er is geen log op inkomende `keys/query`- en `keys/claim`-vragen of op to-device
      leveringen, dus deze vraag is uit rij-tijdstampen gereconstrueerd in plaats van uit één regel
      in het log (hoort bij Observability).
* [ ] **PR-3 — Presence door een filter heen:** een filtersectie `presence` wordt aanvaard en
      genegeerd; `types`, `not_types` en `senders` moeten ook voor de `m.presence`-events van de
      toepassing worden.
      *Proof:* een filter met `"presence": {"not_types": []}` en één met `senders` van alleen de
      lezer zelf, en wat de `/sync` dan draagt.
* [ ] **SY-4 — Sliding sync as a stock-0.19 client reads it:** ~~`invite_state` where MSC4186
      writes `stripped_state`~~ - **dat deel is gedaan** (2026-12-26): een uitnodiging en een
      knock dragen hun gelaagde staat nu onder beide namen, want de matrix-rust-sdk van Element X
      beslist "uitgenodigd" alleen aan de aanwezigheid van `invite_state` en archiverde de kamer
      anders als leeg-binnen (FINDINGS 2026-12-26; getesteld door
      `TestAnInvitationNamesItsStrippedStateAsStockClientsReadIt`; veldbewijs geleverd op
      `matrix.example.org` bij v0.2.76, 2026-12-26: de uitgenodigde krijgt `invite_state`
      naast `stripped_state` en zijn join slaat). Over zijn nog de
      MSC4531/4548/4551-regels (initial receipts en list state wanneer een extension voor het
      eerst aangaat). Tracked as ledger row L6.

## Receipts, reads and notifications
* [x] **PU-2 - Een gelezen kamer blijft een badge houden.** **gedaan, live in v0.2.56** (2026-12-07).
      Bewijs: `tests/compat/unreadbadge_test.go` vraagt de velden `notification_count` en
      `highlight_count` *bij naam* op de draad, in een gewone én een versutelde kamer (rood gezien: "a
      client that is not told the count fell to zero keeps showing the old one"). Veldmeting op de live
      server vóór de fix: na `read_markers` antwoordde `"unread_notifications":{}` - de ankers in de
      database schoven wél op, de cliënt kreeg het alleen nooit te horen, en in een versutelde kamer is
      `notification_count === 0` het enige ontsignaal dat matrix-js-sdk hanteert. Dezelfde loop na de
      uitrol: `"unread_notifications":{"notification_count":0,"highlight_count":0}`, ook wanneer een
      filter om de per-threadcijfers vraagt. Wat bij de cliënt blijft (FINDINGS.md): een *highlight* in
      een versutelde kamer aanvaardt hij alleen als zijn eigen teller al nul is, dus die pill is daar
      MSC2654-werk en niet serverwerk.

* [ ] **PU-1 - Push notifications arrive after the switch.** Proof: `@operator` and `@family-a` each get
      one on a DM. Two defects stood in the way and both are fixed on main (`5c687b9`): the notify body
      sent `tweaks` as the push-rule action list, which the real gateway answers with
      `400 tweaks is of invalid type` (measured against `https://matrix.org/_matrix/push/v1/notify`), and
      a 400 was read as "this pushkey is dead", so attempts deleted the registrations they depended on.
      Their pushers are therefore gone from this server and must be brought back:
      `lattice import-synapse … -only push -force`, or let the app register again. Then read the
      gateway's answer in the log — every path that forgets a pusher now names itself.

* [ ] **PU-2 — De badge die de banner ruimt.** Zie FINDINGS 2026-12-17 (zevende): een receipt of
      read marker stuurt elke http-pusher nu de nieuwe unread (body zonder event, Synapse-vorm),
      onthouden per gateway-groep en vergeten bij elke nieuwe notificatie. Op main, nog niet
      live: pas na deze uitrol verdwijnt een gelezen notificatie van de telefoon zonder de app
      te openen.
      *Proof:* `tests/compat/pushbadge_test.go` — badge-null na een receipt, en de tweede nul
      reist mee nadat er tussendoor een notificatie is geweest.

* [ ] **NT-1 — `TestThreadedReceipts`** — the one threaded-receipt name Complement holds
      red; the MSC4102 in-sync name is green.
* [ ] **NT-2 — MSC4306/4308 thread subscriptions**, with the `postcontent` push-rule kind.
      *Proof:* `TestBumpTags` and `TestThreadParticipationPushRule` green.
* [x] **TY-2 — Typing statements replace each other and expire** — **op main, nog niet live.**
      Typing is een toestand, geen gebeurtenis: een vernieuwing vervangt per bestemming de regel die
      nog wacht (`typing:<roomID>:<userID>`, via `OutboxRepo.Replace`) en een stelling ouder dan
      `TypingStatementLifetime` (1 min; een cliënt mag maximaal 30 s vragen) wordt niet meer
      bezorgd. Gemeten op de live server: **158 `m.typing`-items voor één kamer** voor een peer die
      een dag niet antwoordde, oudste 23 uur — in één burst bezorgd zou elke enkeling zeggen
      "typt nú".
      *Proof:* `tests/federation/typingqueue_test.go` — drie vernieuwingen laten één rij achter, de
      "gestopt"-zin haalt de vorige in, een verouderde stelling wordt weggegooid in plaats van
      afgeleverd en een verse reist daarna nog wél. Rood gezien: "three renewals queued 3 typing
      statement(s)", "saying somebody stopped left 4 typing statement(s), want one", en met de
      pruning uitgezet "was told @alice:one.example is typing from a statement written three minutes
      earlier". De uitrol ruimt de bestaande 158 vanzelf.

* [ ] **NT-3 — A rule without conditions always matches** and this server disagrees; a
      push-rule unit test pins the specification's wording.
* [ ] **NT-4 — The rest of what v1.17 says the default rules are** (split from the v1.11
      work already done).
* [x] **NT-5 — Mentions & keywords in encrypted rooms (MSC4028)** — **built on main, not
      released.** Both names are seeded directly after `.m.rule.master`
      (`push.RuleEncryptedEvent` and `push.RuleEncryptedEventUnstable`), disabled, and one switch moves
      both. The MSC's own precondition was the real bug: `push.OrderRules` did not put the rules an
      account wrote itself before the server defaults, so a room muted by hand lost to the mention
      rules. Default rules version 6, so accounts that exist - imported ones included - are repaired at
      start without undoing what anybody switched off.
      *Proof:* `tests/compat/pushrules4028_test.go` — with the rule on, an encrypted event in a
      mentions-only room reaches the notifications list and an ordinary message does not; a hand-muted
      room stays silent; both names read the same switch; an account written by the previous release is
      given both rules and keeps its own choices. Both halves seen red first by building the bug in
      ("a room the person muted by hand still pushed", and "switching
      `.org.matrix.msc4028.encrypted_event` to true left `.m.rule.encrypted_event` at false").
      *Open, and not ours:* the rule is seeded off, so a client has to turn it on for the mentions
      setting to work - and the unread counts of encrypted rooms stay a client-side computation either
      way, because this server cannot count highlights it cannot read.

## Federation
* [x] **FL-1 - Transactions for a destination that answers nothing** — **live in v0.2.68**
      (uitgerold 2026-12-12 15:32 CET, beeld `1af60fa665ea`). De eerste pass liet de wachtrij van
      **1 553 → 325** items vallen, er staat geen enkele rij meer ouder dan 24 uur, en de peer die
      zes dagen zweeg staat van 1 541 naar 319 (oudste 12-11 16:35 = precies binnen het venster) —
      hij loopt met ~14 presence-EDUs per uur weer vol en de horizon houdt het op één dag.
      *Twee rapportage-fouten gevonden doordat het commando niet bij de tabel paste* (FINDINGS):
      de per-bestemming-splitsing `pdus`/`edus` bond niet (GORM-afkorting tegenover SQL-alias) en
      was overal 0/0, ook in `GET /_lattice/federation/queue` — gerepareerd met `column:`-tags en
      `TestTheQueueTellsEventsAndEphemeralApart` (rood gezien als 0/0); en het onderhoudsrapport
      noemde zijn eigen nieuwe aantallen niet in de log.
      *Derde, uit dezelfde vergelijking:* `oldest` in dat rapport was de leeftijd van de
      transaction in flight, niet van de oudste wachtrij-rij, en de lijst sorteerde op alfabet in
      plaats van "oldest first" zoals de toezegging luidt. Nu gescheiden (`txn_created` is een
      eigen veld) en op oudst wachtend werk gesorteerd — `TestATransactionInFlightDoesNotPoseAsThe-
      OldestItem`. Alles hierboven staat op main en is **nog niet live** (0.2.69 bevat alleen de
      kolom-tags en de logregel). De wachtrij groeide zonder einde én
      zonder zeg: gemeten **1 553 items over 4 bestemmingen**, waarvan **1 541 voor één peer die
      zes dagen geleden zweeg na 968 pogingen**, plus vier items voor een server die ontmanteld
      is en ze dus nooit kan ontvangen. Drie stukken, elk rood gezien:
      *horizon* — `RunMaintenance` laat verkeer ouder dan `-federation-outbox-age` (default
      `service.OutboxAge` = 24 h, 0 = bewaar tot het bezorgd is) gaan en rapporteert het aantal;
      `OutboxRepo.Prune` stond al in het contract mét het betoog ("een PDU die een dag niet
      bezorgd kon worden is een PDU waar de kamer voorbij is, via de graaf terug te halen") maar
      had géén enkele aanroep en géén enkele test;
      *bonnetje* — `DropDestination` geeft aantal, pdu/edu-split, oudste en nieuwste, wat bleef,
      en de transaction in flight die met de lege queue meegaat (die bewaart zijn eigen payload,
      dus achterlaten zet de gedropte bytes bij de volgende poging weer op de draad) - gemeten als
      de enige stille manier waarop een drop kon falen: herhaaldelijk;
      *commando* — `lattice federation-drop [<bestemming>] [-older-than …] [-yes]`: zonder naam de
      lijst per bestemming (oudste eerst, met pogingen en laatste fout), met naam een rapport dat
      níét verandert, met `-yes` de drop met receipt. De naam is `federation-drop` en niet
      `federation-flush`, want `-federation-flush` is al de *interval*-vlag van de server ("hoe
      vaak verkeer naar een peer opnieuw wordt geprobeerd", default 1 s). Toetsen: droppen zonder `-yes`
      verandert niets; een onbekende bestemming zegt dat en noemt wat er wél staat; een
      buur-bestemming blijft onaangeroerd; een peer met werk houdt zijn retry. Bewezen door de
      twee fouten in te bouwen (retry blijft staan; alle transactions weg).
* [ ] **ST-9 - Stop the process instead of killing it.** SIGTERM is caught, `server.Shutdown` gets ten
      seconds, and a `/sync?timeout=30000` is an active request for thirty - so podman escalates to
      SIGKILL on every rollout and the housekeeping stops and the database close never run. Measured,
      both exits written up (docs/FINDINGS.md, 2026-12-10). *Proof:* a restart whose log ends in
      `shutdown complete` rather than nothing, chosen between `stop_grace_period: 35s` + a matching
      budget and `server.BaseContext = ctx` (which ends the waits at once but aborts queries that were
      midway and would otherwise have answered).
* [ ] **OPS-4 - What the old homeserver left on disk.** Nothing runs it and the inventory says so, but
      three things are still there: its config directory with signing keys (86 MB), its media store
      (4.7 GB - 606 files were imported 2026-12-07, the rest stayed behind on purpose), and two dead
      Caddy sites (`jwt…` for the retired JWT service, `turn…` for eturnal). *Proof:* an operator
      decision per line, then `git log` in the inventory plus `caddy validate` and a restart for the
      sites; the data has no proof and no undo, so the operator's word is the record.

* [ ] **FE-1 — Stop forgetting a refused device-list announcement**: keep a pending set per
      destination, mark `(destination, user)` dirty when the ephemeral part is refused, and
      re-send it on the next successful transaction. *Proof:* `tests/federation/keys_test.go`
      stops flickering over twenty runs, and a new test refuses one EDU, heals the peer, and
      sees the announcement arrive without another change.
* [ ] **FE-2 — Ask for partial state when joining** (`omit_members`, MSC3706). Answering it
      is green since this week; joining a large room still pulls every member.
      *Proof:* a two-server test with a hundred members where the answer's `members_omitted`
      is true and the joiner's state still resolves.
* [ ] **FE-3 — A join has no budget of its own**: a key document is fetched under ten
      seconds and a slow server can hold the whole handshake.
* [ ] **FE-4 — Do not ask a peer for state a join already handed over.**
* [ ] **FE-5 — Rejected-event bookkeeping** (`/missing_events` and the rejected-event
      routes) — four Complement cases.
* [ ] **FE-6 — Federation `POST /v1/publicRooms` at v1** (both public-room routes were
      registered at `/v3`).
* [ ] **FE-7 — Outbound address policy**: what a name may resolve to before this server
      dials it (the SSRF question, asked of ourselves).
* [ ] **FE-8 — Wire `OutboxRepo.Prune` to maintenance** — the queue keeps what a peer never
      received, forever.
* [ ] **FE-9 — Publish local room-directory entries outward** (`/query/directory` answers;
      the publishing side is thin).
* [ ] **FE-10 — Audit the outbound surface the way the invite was audited**: every path that
      hands a stored event to a peer goes through `transportPDU`; the audit should be a
      table in FINDINGS, not a memory.
* [ ] **FE-11 — Knocking exercised** by a real client across a server boundary, not only by
      our own two-server cluster.

## Calls (MatrixRTC)

* [x] **RT-13 - Calls are unstable: "livekit InternalError", both sides on "waiting for media" after a
      RESOLVED 2026-12-17: the mobile disconnects were neither this nor the feared dialect split -
      @enimatek was PL 0 in every pico DM while a call claim is a state event needing state_default
      50, so the phone could never write its own membership (FINDINGS vierde + vijfde bevinding).
      Granted PL 100 from the bridge as @pico; calls now hold in both directions with video, and the
      whole household runs on the legacy org.matrix.msc3401.call.member dialect - no m.rtc.member -
      which is what L1 (RT-2) now has measured proof it must keep serving.
      while.** **Root case found and fixed on main 2026-12-17, awaiting rollout** — every
      `get_token` on the live server answered 500 `duplicated key not allowed` since the daily sweep
      soft-deleted the room's ledger row on 12-07 18:40: the row became invisible while its unique
      LiveKit room name stayed in the index, and the name is derived from `(room_id, slot_id)`, so
      every later call in that Matrix room collided with the ghost. FINDINGS 2026-12-17 has the chain
      and the field timestamps; the fix (forget hard, heal ghosts on write) is pinned by
      `TestACallInARoomTheSweepAlreadyForgottenStillGetsAToken` and
      `TestASeatRewrittenAfterTheSweepIsStillJudged`, both seen red with the exact field error.
      The 2026-12-06 measurements stand for the *other* symptom: every participant connects `udp`
      directly — a phone on Wi-Fi or a NAT that breaks later has no relay (RT-10) — and
      `webhook.urls` is still unset, so a token is never revoked early and a stale participant can
      hold a seat. Proof still wanted after the rollout: one real call that survives its own
      thirty minutes (RT-4), and the same call from a phone on cellular data (RT-10).
      **Solved on top of it, 2026-12-17 (v0.2.72):** "disconnected immediately" when the
      sticky-only client joined a call the other side wrote in the legacy dialect was this
      server not advertising `org.matrix.msc4354` in `/versions` while implementing it — the
      clients read exactly that flag. FINDINGS 2026-12-17 (tweede bevinding), pinned by
      `TestVersions`.

* [x] **RT-1 — Read MSC4354 stickiness on `/state` too.** **Gemeten en afgevallen, 2026-12-17:**
      the premise was measured against Synapse develop, and its `RoomStateEventRestServlet` parses
      no sticky parameter at all — stickiness rides on `/send` and on the delayed-event body, where
      `state_key` and `sticky_duration_ms` may *not* combine (FINDINGS 2026-12-17). Element's
      `/state` writes are `org.matrix.msc3401.call.member`, the legacy dialect, which has no
      stickiness to read; Lattice honours it through ledger row L1 with the event's own `expires`.
      Accepting stickiness on `/state` would add a dialect the reference implementation does not
      speak. If a real client is ever measured sending it there, this line comes back.
* [ ] **RT-2 — Ledger row L1**: `org.matrix.msc3401.call.member` is still the dialect the
      clients here write. **The lever is in since v0.2.72 (2026-12-17): `/versions` now
      advertises `org.matrix.msc4354`** — the flag matrix-js-sdk and Element Call ask before
      writing `m.rtc.member` — and the sticky-only client that refused the mixed room
      (`CLIENT_REQUEST_LEAVE`, FINDINGS 2026-12-17) has no legacy member to refuse once both
      sides switched. The operator is chasing the SDK versions; the row and its counter stay
      until a real period of calls shows it unused.
* [ ] **RT-3 — MSC4195 `delegate_delayed_leave`**, so keeping a call alive is the server's job rather
      than the client's timer. Measured 2026-12-06: Element Web knocks on
      `unstable/io.element.msc4195/rtc/livekit/delegate_delayed_leave` and gets 404 here *and* from the
      operator's Synapse, and calls work on that Synapse — so the absence is tolerated and this is not
      the field failure. It stays wanted: it is what makes a call survive a closed tab.
* [ ] **RT-4 — The M1 gate**: two accounts, two browsers, a real call, measured — the
      session-long soak (30 minutes) has never been done since the reconcile fix.

* [ ] **RT-12 — Give the rooms that have none their open slot.** MSC4196 names the server-side
      alternative to the client writing `m.rtc.slot` at `/createRoom`: write it once into the rooms that
      predate it, so an absent slot event can mean "not enabled" again and ledger row L9 can be dropped.
      *Proof:* a room imported without one holds an open `m.call#room` afterwards, `SlotlessRoomUses`
      stops growing, and calls in it keep working.
* [ ] **RT-11 — Restart pi-courier on the box that runs it** (it is not on host.example.org: no unit, no
      container, nothing in `~/iac`). It synced as @bot-a with a Synapse position and met the refusal
      v0.2.47 removed; a client that exits on that error stays exited until somebody starts it again.
      *Proof:* a message sent to it is answered, and `podman logs lattice-homeserver` shows no further
      `a batch token from another server arrived` line naming that device.

* [x] **RT-5 — What the operator's Element Web speaks, answered by measurement.** Publishing the
      well-known `rtc_foci` did not fix it, and the reason was not the door but the **name**: their
      build asks for a transport of type `livekit` and our answer said only `m.livekit`, which
      element-call turns into `MISSING_MATRIX_RTC_TRANSPORT` while `/rtc/transports` answers 200.
      One SFU is now announced under both spellings and served at MSC4195's old unstable paths
      (ledger row L7, release v0.2.45). Smaltino, asking `m.livekit`, never noticed either way.
* [x] **RT-6 — v0.2.45 confirmed in the field: Web↔Web calls work.** The transport-name fix landed it.
* [ ] **RT-7 — Confirm the `canPublishData` grant with Element X (v0.2.46).** The one-directional
      "waiting for media" — X saw no video from a peer while that peer saw X — traces to a grant
      MSC4195 does not write and LiveKit defaults to false, which blocks the E2EE frame-key handshake
      on the data channel. *Proof:* that same call with video in both directions while the SFU still
      logs `encryption: "GCM"` on the published tracks: encrypted *and* visible. If one direction
      still stalls, the next thread is LiveKit's own `dependencyDescriptorExtID mismatch` line.
* [x] **RT-8 - An ended MSC4354 claim is not retired when its replacement arrives.** **Ontskipd en
      groen bevonden, 2026-12-17 — en de voorgestelde reparatie was verkeerd.** De test is
      geschreven en groen op de huidige code: de nieuwste claim wint, en een leave zegt leave — dat
      is de read-fix van 12-06 zelf. Retireren bij `append` botst met MSC4354 zoals merged: "There
      is no mechanism for sticky events to expire earlier than their timeout value", vervanging is
      daar future-work, en Synapse' `sticky_events`-tabel wordt alleen van *verlopen* rijen
      ontdaan (gemeten in PR #19365; FINDINGS 2026-12-17).
      `go test ./tests/compat/ -run TestReconcileClearsASeatWhoseClaimHasEnded` — groen, en opnieuw
      rood gezien door de claims oudst-eerst te lezen (`the pass removed []`), zodat de assertie
      blijft bijten.
* [ ] **OPS-6 - A way to retire a room.** `lattice remove-user` deactivates an account and reserves
      its name, but the rooms that account created stay: verifying the by-id read left
      `!<room-id>:matrix.example.org` behind, owned by an account that can no longer hold a token, so
      nobody can `/leave` it and no command can. Measured on the live server 2026-12-09: **51 rooms,
      10 of them created by deactivated accounts**, 34 accounts of which 23 deactivated - the residue
      of every verification run since the switch-over. The `rooms` table already carries a `deleted_at`
      column and no code writes it. *Proof:* `lattice remove-room <room-id> -yes` (or an admin route)
      marks it and the room stops answering for members and peers, with a test that a retired room is
      absent from `/sync`, `/hierarchy` and `/publicRooms`.

* [ ] **OPS-5 - A stop that finishes inside the timeout.** Releasing on 2026-12-09 logged
      `StopSignal SIGTERM failed to stop container lattice-enimatek in 10 seconds, resorting to
      SIGKILL` - every stop, so every deploy pays it. `cmd/server/main.go` does catch `SIGTERM`; what
      does not return is the shutdown waiting on requests that are open on purpose, a `/sync` long-poll
      of up to thirty seconds. Either the listener closes idle and long-poll connections on shutdown
      (`http.Server.SetReadDeadline` in `BaseContext`, cancelled when the process is told to stop), or
      `stop_grace_period: 35s` goes in the compose block and podman waits it out politely. *Proof:* a
      deploy whose log holds no SIGKILL line, and `RestartCount=0` with a container that stopped of
      its own accord.

* [ ] **OPS-1 - An operator view of the sessions this server holds**: who, which device, from where,
      last seen, and an action to end one. A takeover with `-sessions` imports every access token the
      source had, and today nobody on the host can audit what arrived - each person can only end their
      own sessions inside Element. Proof: an `lattice list-sessions` filled by a test with two accounts
      and an expired token.
* [ ] **RT-10 - Relay for calls, the modern way.** `livekit-eturnal` only ever served legacy 1:1 ICE (stopped 2026-12-07 after a measurement of 0 allocations in its whole log, so this is now the only relay question left on the box)
      (`turns:turn.example.org` on a port nothing listens on, while eturnal serves 3478) and is retired
      with Synapse - docs/SWITCHOVER.md 5.4. What the client sees meanwhile is measured: turnServer
      answers `200 {}` exactly like a TURN-less Synapse (FINDINGS 2026-12-17, derde bevinding), so a
      legacy 1:1 attempt now fails quietly on host candidates instead of crashing ICE construction.
      LiveKit's own TURN sits at `turn: enabled: false`, so the
      MatrixRTC path has no relay at all today. Measure before configuring: one call from a phone on
      cellular data (not the Wi-Fi); if Wi-Fi works and cellular does not, enable LiveKit's `turn:`
      block (domain + ACME certificate) and retest. Enabling it restarts the SFU and drops live calls,
      so it is a planned action, not a fiddle.
* [ ] **RT-9 - Say who sits on the SFU.** `live_kit_seats` now records every join token this server
      signs, which is what separates "their claim ended" from "we never seated them". Only the
      reconcile pass reads it; an operator view of the seats per room is the next use.

- [x] **SEC-5** A preview is a fetch, so an anonymous preview was an open fetch: `/_matrix/media/v3/preview_url` answered without a token on v0.2.60, live for about half an hour. **Live gefixt in v0.2.61** (2026-12-12): beide spellingen antwoorden 401 `M_MISSING_TOKEN` en het aantal uitgaande haals blijft nul voor een vrager zonder token — dat is de assertie, vastgelegd in `tests/compat/urlpreview_test.go`. Aanwezigheid van dezelfde klasse, nu ook dicht: `GET /presence/{userId}/status` antwoordde `curl` met `"presence":"online"` en onderscheidde bestaande accounts (200) van onbestaande (404); het is een `a.authenticated`-route, gepind in `tests/compat/presence_test.go`. De staande les: audit de ongeautoriseerde routes voordat iemand het vraagt.

- **ME-8** v0.2.60 carries the three refusals fuzzing earned (an event citing an empty event id, a peer's media type that could carry a header line, a sliding-sync window starting past the end) **and** the URL previewer. Live with `-url-previews` on `matrix.example.org`; private addresses stay refused, so a link to something inside the house yields no card by design. Proof still owed: `TestUrlPreviewCantGet` if a refused source ever matters, and thumbnails of preview images.

## Media

* [x] **ME-2 — `TestUrlPreview`: URL previews, built with an address policy** (built 2026-12-10).
      `GET /_matrix/media/v3/preview_url` was a stub answering `M_NOT_IMPLEMENTED`; the README claimed
      "preview_url answers, the oEmbed half does not", which was too generous twice over: nothing
      answered, and oEmbed is in no specification at all - it is Synapse behaviour (`synapse/media/
      oembed.py`), carried here because the previews people saw before a migration were built that way.
      `internal/urlpreview` fetches the page, reads its Open Graph tags (both spellings of an empty
      element), falls back to `<title>` and `description`, follows an oEmbed pointer and maps its
      fields as Synapse does, stores the picture as this server's own content with its byte size and
      pixel dimensions, caches per URL with a cap, and logs a host and a reason rather than a user's
      URL. Off by default (`-url-previews`), because the URL is the user's choice: the guard refuses
      every non-public address **at the dial**, below the resolver, so a DNS record that answers
      `example.org` with `169.254.169.254` is checked as the address it dials. Measured with the guard
      deliberately removed: the same request then read this server's own API back as a preview.
      `-url-preview-allow-private` and `-url-preview-networks <CIDR>` exist for an operator who means
      it; the Complement entrypoint now passes both, because the suite's web server is on a private
      network - the same reason Synapse's own Complement config enables previews.
* [ ] **ME-1 — `TestRoomImageRoundtrip`.**
* [ ] **ME-3 — `POST /_matrix/media/v1/report`.**
* [x] **ME-7 — A version prefix is not enough: `/context`, `/messages` and `event/{id}` on `/v1`
      too** (built 2026-12-08, live in v0.2.58). Media taught us this and `/context` proved it again: the media routes
      answer both prefixes, these three answered only `/v3`, so a caller on `/v1` got `M_UNRECOGNIZED`
      - not `M_UNKNOWN_POS`, which a client knows what to do with. It matters because `Room
      .refreshLiveTimeline` rebuilds a room through `/context`: when that answers nothing, the room is
      left empty instead of reloaded. Probing this after the roll-out found the larger half: the
      specification's `GET /event/{eventId}` - an id with no room around it - was answered by **no**
      prefix at all, so it is registered at both and its room is taken from the event, with the same
      404 for an absent id and one behind a closed door. *Proof:* `TestContextMessagesAndEventAnswerAtV1Too`
      (`tests/compat/history_test.go`) asks all three at both prefixes, with an unauthenticated call
      still reaching the authentication layer at each.
* [x] **ME-4 — Carry the media under its own id** (plan: `docs/IMPORT-PLAN.md` M11; built 2026-12-06).
      `-media none|avatars|recent|all` with `-media-store`, `-media-since 90d` and `-media-max 500MB`.
      Bytes are written under the id the old server gave them, so every `mxc://` inside imported state
      resolves without a rewrite. Measured on the real source: avatars **43 files / 1.6 MB**, `recent 90d`
      608 / 248 MB, `all` 1 057 / 380 MB, with 2 288 rows whose bytes are gone and 26 `url_cache` previews
      reported under their own reasons; one referenced avatar has no file and is named individually.
      *Proved by:* `TestImportSynapseCarriesThePicturesTheRoomsPointAt` (bytes, `Content-Type` and the
      `mxc://` from the room state all agreeing, and the download endpoint serving them),
      `TestImportSynapseContentWindowAndCap` (window, cap, dry-run sizing, a wrong store path named).
* [x] **ME-5 — A window on the timeline** (`docs/IMPORT-PLAN.md` M12; built 2026-12-06).
      `-history-since 90d` carries the conversation of the rooms this run imports into, as ordinary
      timeline events, with positions from this server\u2019s own counter, the relation columns filled in,
      redactions applied and the graph leaves repaired. Measured: 19 146 events into 16 rooms, 131 already
      here, 37 redacted, 26.5 MB of JSON; a dry run says the same numbers before anything moves.
      *Proved by:* `TestImportSynapseCarriesTheConversationOfTheWindow` (`/messages` pages back to the
      carried messages and not past them, and a message sent afterwards still lands on a single leaf) and
      `TestImportSynapseLeavesTheTimelineAloneByDefault`.
* [x] **ME-6 — Content belongs on the filesystem, the database stays the authority** (raised by the
      operator on 2026-12-06: *"je wilt niet dat de database groeit met blob data"*). Built as designed:
      `-media-path` (default a `media` directory beside `-db`, so the existing `/data` mount keeps
      working), bytes in `xx/yy/<key>` through a temp file and a rename, and the row keeping
      `storage` (`inline` | `file`), `storage_key`, `sha256`, `size` as the authority over what exists.
      Uploads and downloads stream (`UploadMediaStream`, `MediaStream`, multipart to a peer fed from a
      reader), so a server's memory is a buffer rather than the largest file it was ever sent; the
      federation cache writes through the same store. A start-time sweep removes files no row claims
      once they are older than an hour and counts rows whose file is gone; `lattice media-unspool
      [-report] [-sweep] [-batch N]` moves what a server already holds, verifying each file's hash
      before rewriting its row, and ends by saying that SQLite has not shrunk and what `VACUUM` would
      reclaim. `GET /_lattice/media` (admin) is where an operator sees where bytes live, how many
      downloads met a missing file, and what the last sweep removed.
      The store is a package (`internal/mediastore`) rather than service internals because three
      commands have to agree on one layout rule: the server, `media-unspool`, and
      `lattice import-synapse -media-path` - whose default is the same rule, so a takeover writes files
      the running server reads. Measured before the change: 50 rows / 8 771 162 blob bytes in an 18.3 MB
      database on `lab.example.org` (48 % content), 8 rows / 930 723 bytes on `lattice-homeserver`;
      `-media all` would have made that a ~390 MB database that never shrinks on its own.
      *Proved by:* `TestContentIsStoredInFilesAndServedByteForByte` (row says file, row carries no copy,
      hash of what was sent, file at `xx/yy/<rest>`, download byte-equal with a matching
      `Content-Length`); `TestAFileThatIsGoneIsNotFoundAndCounted` (`M_NOT_FOUND`, the counter moves, and
      an empty reservation keeps its `504` because those are different answers); `TestMixedStorageServes
      BothShapes` (an old inline row and a new file row served by one server, and the inline row not
      moved by a restart); `TestSweepRemovesWhatNoRowClaims` (orphan and stale part file gone, claimed
      file and a one-minute-old file left); `TestMediaUnspoolMovesTheBytesOutOfTheDatabase` (report,
      hash, empty column, byte-equal download afterwards, second run has nothing to do);
      `TestFileStoreWritesTheLayoutItReads`, `TestFileStoreRefusesOneBytePastTheCeiling` (including
      `MaxInt64` meaning "no ceiling"), `TestFileStoreStillReadsRowsThatCarryTheirOwnBytes`,
      `TestDefaultDirIsBesideTheDatabase`, `TestSweepLeavesAFileItCouldStillBeWaitingFor`; and
      `TestImportSynapseCarriesThePicturesTheRoomsPointAt` amended to pin that imported avatars arrive
      as **files** with the row naming them. Gotchas in `docs/FINDINGS.md`.
      *Still open, deliberately:* `-verify` does not ask questions about content yet (it compares
      per-account sections), and a thumbnail disk cache is now possible but unbuilt.

## Operators and operations

* [ ] **OP-1 — `/metrics`**: queue depth and age per destination, events per minute, sync
      connections, backfill asks and what they returned, legacy counters. *Proof:* a test
      that scrapes it and finds the names with plausible values.
* [ ] **OP-2 — Rehearse backup and restore** and write the drill down: a file copy of a live
      SQLite database is easy to get wrong, and it is currently untested.
* [ ] **OP-3 — Signing-key rotation drill** against a peer that cached the old key.
* [ ] **OP-4 — An admin surface beyond the four routes**: user list/get/update/reset, room
      list/details/delete, force-join, purge.
* [ ] **OP-5 — Legacy counters that survive a restart** (`legacy_usage` table) and counters
      for the L3/L4/L6 unstable names, so a zero over days means something.
* [ ] **OP-6 — Soft delete is a standing trap** across the 37 models and it leaks, and on
      2026-12-17 it cost the calls: the `livekit_rooms` sweep soft-deleted a row whose unique
      LiveKit room name stayed in the index, and every `get_token` for that Matrix room answered
      500 for ten days (FINDINGS 2026-12-17; fixed there: forget hard, heal ghosts on write).
      Every
      soft-deleted row is a query that must remember the filter.

## Migrating from Synapse

* [ ] **IM-1 — Announce imported devices** to the peers that share a room
      (`m.device_list_update`), which is the step that makes a takeover visible to the rest
      of the network. *Proof:* a second Lattice re-queries the imported keys after a run and
      finds them without being told.
* [ ] **IM-2 — Unique index including the fallback flag** (`uq_otk_user_device_key`) so a
      one-time key and a fallback key with the same id can coexist instead of one being left
      behind. Needs a migration.
* [ ] **IM-3 — The lab takeover with the operator present**: cross-signing verifies in
      Element from a fresh device, SSSS unlocks, key backup restores, no re-login, still in
      the channels. Until then the feature is *built, not certified*.
* [ ] **IM-4 — The "whole server, twice" rehearsal** (M9) that proves idempotency at scale.

## Quality gates

* [ ] **QA-1 — Take the block lists down as names go green** (15 client-API, 14
      server-server) and keep the run honest: zero results is a failure.
* [ ] **QA-2 — Decide what `/versions` may claim**: the list stops at **v1.11** while the
      endpoint index this server implements reaches further. Either raise the claim with the
      endpoints behind it, or keep it and say why.
* [ ] **QA-3 — A scheduled full Complement run**, if the cost can be bounded, so upstream
      drift is caught before a release rather than during one.
* [x] **QA-4 — Fuzz targets for the parsing paths** (built 2026-12-09). Eight: a content path that
      may not leave its directory, a canonical form that is the same document twice and indifferent to
      key order, a signature that proves only the bytes it was made over, the two key/signature
      decoders, the field readers of an arriving PDU, the stored id lists and the filter grammar, and
      push-rule matching. The first round (~19 million inputs) earned one real finding and it is fixed:
      `{"auth_events":[""]}` handed an empty event id to about twenty callers, where it reads as a
      parent this server has never seen and no backfill can ask anybody about. Refused in
      `applyIncomingPDU`, dropped in `idsOfPDUList`, pinned by
      `internal/service/testdata/fuzz/FuzzPDUFieldReadersRefuseWhatTheyCannotRead/peer-cites-an-empty-id`
      — which `go test` replays on every push, the property that makes fuzzing affordable here.
      Running the search: the `fuzz` input on `ci.yml`'s dispatch (seconds per target; empty skips it).
      Why the round's reds were mostly mine: docs/FINDINGS.md, including `ed25519.GenerateKey` ignoring
      its `rand` argument since Go 1.20.
* [x] **QA-8 — Fuzzing in the pipeline, not on request** (built 2026-12-10). `deploy/ci/fuzz-sweep.sh`
      discovers the targets from the source - a hand-kept list stops covering the newest target the day
      one is added - runs each for `FUZZ_SECONDS` (20 on a push, 90 on the weekly round, whatever is
      typed on a dispatch) and publishes a table of target, package, inputs tried and verdict to the
      run's page, with the logs and any minimised input as a thirty-day artifact. `deploy/ci/test-report.py`
      does the same for the suites from `go test -json`: counts per package, the names of the failures
      with their file and line, and a loud line when nothing ran at all. `README.md` carries a badge per
      job so a visitor sees green without opening anything.
* [x] **QA-9 - The security lane** (built 2026-12-10). `deploy/ci/security-scan.sh` runs `govulncheck`,
      `gitleaks` and `gosec` on every commit and publishes one table beside the test and fuzz reports,
      with the three reports as a thirty-day artifact. What it took to get to zero is written in
      `docs/FINDINGS.md`: gitleaks' default rules are off (71 fixture hits - a homeserver's tests must
      hold things shaped like tokens) and `.gitleaks.toml` names the credential shapes that count here,
      saying plainly that a shape outside the list is not caught; it scans `git archive HEAD` so the claim
      is about what we publish; gosec's 45 findings triaged to 0, two of them real (log injection from
      peer-chosen values, now `matrix.LogSafe`, and `0o755` on a tree holding password hashes); and the
      first `govulncheck` run caught CVE-2026-97054 in CI's own toolchain, which sent `go.mod` and the
      Dockerfile to a shared, named `go1.26.12`. `SEC-1` to `SEC-4` below are what the sweep showed it
      cannot see.
* [ ] **QA-6 - The load harness for the read paths** (T-4040, T-4096b): the half fuzzing cannot answer,
      which is how many concurrent `/sync`s a server serves before it stops being quick, and what a
      `/messages` page costs a room of 40 000 events. *Proof:* a number per path, measured twice on the
      same build, with the regression it catches named.
* [x] **QA-7 — Fuzz the sliding-sync window** (built 2026-12-10, 36,9 M inputs). It earned its keep on
      the third seed: `slidingRangeBounds([10,12], 5)` clamped both ends with `min` and answered `4..4`,
      so a client paging past a list that had shrunk got **the last room in the list**, presented as the
      new page. A window that begins at or past the end now selects nothing. The target holds four
      things: validation refuses and names what it refused, what it accepts stays inside the caps, the
      folded window covers every pair it was made from, and the page is a piece of the list.
      The importer reading a foreign database is **not** fuzzed, on the operator's word: fuzzing a
      SQLite file tests SQLite. A row-shape target (arbitrary column values from a source table never
      inventing an identity) remains possible if that surface ever wants it.
* [ ] **QA-5 - Audit the `omitempty` tags on sync and room-state responses.** Every optional field a
      homeserver can omit is a signal a client may be waiting for: the mention badge stayed on screen for
      weeks because `notification_count: 0` was dropped and the client read "absent" as "unchanged"
      (fixed for the two unread counters on 2026-12-09). *Proof:* one table of every response struct with
      an `omitempty`, saying for each which client waits for its absence and what it does then.
* [ ] **SEC-1 - Support a reverse proxy, honestly.** The rate limiter keys on `r.RemoteAddr` and the
      comment says it is "not a spoofable header" - true, and the consequence is that behind Caddy every
      client in the house arrives as the proxy address, so one person's flood exhausts the bucket for
      everyone and an audit line can never name who acted. *Proof:* a `-trusted-proxy <CIDR>` flag; when
      the connection comes from a trusted proxy the address taken is the last hop `X-Forwarded-For` added
      and not the first, plus a test that a client-supplied `X-Forwarded-For` through an untrusted
      connection changes nothing.
* [ ] **SEC-2 - The access-control suite.** No tool writes this one and it is the largest gap: a homeserver
      is one object-level-authorisation question asked 400 times. Two accounts and a table of the endpoint
      shapes asserting B cannot read A's room state, `/messages` after leaving, `/keys/query` details,
      media of a room B is not in, or an admin route - and that a token minted for A never acts as B.
      *Proof:* one row per endpoint, each red against a server that leaked and green after; today six of
      57 compat files touch cross-user access at all.
* [ ] **SEC-3 - Sign the image and ship an SBOM.** A visitor today pulls `:latest` on trust: no signature,
      no provenance, no package list. *Proof:* `cosign sign` on the tag from the release workflow with the
      keyless certificate recorded, `syft` SBOM attached to the release, and a pinned digest in README that
      `podman pull`s to the same image id the CI run printed.
* [ ] **SEC-4 - Give the limiter an injected clock.** It can only be tested against wall time, and that is
      how `TestRateLimitShape` came to assert a machine-speed property and fail under `-race` (fixed as a
      test, not as a design). *Proof:* the limiter takes a `now func() time.Time` like the sweep loops do,
      and a test drives refill, burst and pruning without sleeping.

## Questions to measure, not to guess

The `retry` audit's open T-numbers. Each one is a question with an experiment attached, and
none of them should become code before the answer is written in FINDINGS.

* [ ] **T-4068** — does `/members` stream as MSC4222 wants (`from`/`to`)?
* [ ] **T-4105** — can a room be upgraded *into* version 12?
* [ ] **T-2005a** — is our state resolution compared against another implementation's
      answers, on the same graphs?
* [ ] **T-4090** — is left-room `state` gated per room or per event?
* [ ] **T-4102** — can the single-event accept path authorise against a room's create event
      when the room is v12?
* [ ] **T-4026** — why did a peer refuse to re-verify our `invite_room_state`? Needs a
      second real peer to answer.
* [ ] **T-4040 / T-4096b** — what do the read paths and the user directory actually cost?

## Deliberately not carried

Not work. Stated so a person hitting it reads a sentence instead of a 404.

* **Application services** — so no bridges, in any form.
* **OIDC / next-auth, SSO, external identity providers.**
* **3PIDs** — email, phone, identity server, password reset by email.
* **Presence asked for** — presence is told, never polled: there is no federation query for it, so a
  server that joins late is handed what is known and a server that says nothing expires. A filter
  section for presence is still accepted and ignored (PR-3).
* **Legacy calling**: the `/sfu/get` flow, pre-MatrixRTC 1:1 `m.call.*` state, and
  `LIVEKIT_FULL_ACCESS_HOMESERVERS`.

The dialects we *do* read, that are not the specification, are the six rows of
[LEGACY.md](LEGACY.md).
