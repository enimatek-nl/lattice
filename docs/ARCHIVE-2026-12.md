# Archive: the working history up to 2026-12-06

This is `docs/TODO.md` as it stood on 2026-12-06, kept verbatim and frozen. It holds the
day-by-day handovers (the "deel" sections), the release-notes chain from v0.2.18 to v0.2.43,
the old red-name tables, and the A–H queue that the work was driven from for two months.

It is not a working document. Current state: [TODO.md](TODO.md). Direction: [PLAN.md](PLAN.md).
Front page: [../README.md](../README.md). Evidence log (append-only): [FINDINGS.md](FINDINGS.md).

---

# TODO / working state

Hand-off document for Lattice (a minimal Matrix homeserver in Go). One file, short on purpose:
what the server is, what is measured, and what is wanted next. Everything else moved out, so
this stays readable.

| File | What lives there |
|---|---|
| **[TODO.md](TODO.md)** (this file) | the measured state, the red list, the queue of what is wanted, and the one-line history of the 26 steps |
| [STEPS-LOG.md](STEPS-LOG.md) | every step worked in full — what it changed, the `Findings worth not re-deriving` blocks, and the `Openings this leaves` lists |
| [COMPLEMENT.md](COMPLEMENT.md) | how the two upstream Complement packages are run, what a run can hide, and the per-group failure record |
| [FINDINGS.md](FINDINGS.md) | verified facts and gotchas (layout, GORM/SQLite, federation ground facts, the harness), what needs a human or a network, what is deferred on purpose, the commands, the house rules |
| [RTC-PLAN.md](RTC-PLAN.md) | the MatrixRTC / LiveKit plan, with its own L-numbered steps |
| [LEGACY.md](LEGACY.md) | every dialect this server accepts that the specification does not write — what it is, the measurement that forced it, what it costs, and the exit that lets it go; the same rows are served at `GET /_lattice/legacy` and one of them is counted |
| [IMPORT-PLAN.md](IMPORT-PLAN.md) | the plan for `lattice import-synapse`: moving an account (password, devices, keys, secrets, backup, push) out of a Synapse database, with M-numbered steps |
| [MIGRATE.md](MIGRATE.md) | the runbook for that move: the consistent copy, one account first, `-verify` as the exit code, the cutover order, the pepper's life, rollback, and what does not come with the person |
| [coverage.md](coverage.md), [coverage-comparison.md](coverage-comparison.md), [spec-coverage.md](spec-coverage.md) | coverage area by area, ours; the Rust reference's document; and a reading of the two against each other |

## Handover of 2026-12-05 (zesde deel) — Complement durfde te zeggen wat er niet liep

- [x] **De volledige-suite-run is weer eerlijk.** `workflow_dispatch` van `ci.yml` met
      `suites: csapi fed` en `run` leeg laat élke test in die suites zien. Daarvoor maakte `run` leeg
      één genoemde test, en meldde `run-suites.sh` nul tests als groen (run 47565950334:
      `fed 0 green, exit 0` — een groen vinkje op niets). Telling op `814630b` (run 47566817738, suite `e3fcff1`):
      **csapi 88 groen / 16 rood / 2 skip van 106**, **fed 76 groen / 15 rood van 91**; op `33bca47`,
      na de `/backfill`-fix hieronder: **csapi 89 / 15 / 2 en fed 76 / 15** (run 47571529363) —
      **`TestMessagesOverFederation` is groen**, rood zolang dit bestand bestaat. `TestLeftRoomFixture` en `TestRestrictedRoomsRemoteJoinFailOverInMSC3787Room`
      zijn groen en gaan van de blocklijsten af; `TestSendJoinPartialStateResponse` was rood en stond
      op géén lijst en staat er nu met reden. Cijfers en naamdiffen: docs/COMPLEMENT.md.
- [x] **Partial state in `/v2/send_join` (MSC3706) — de parameter was niet het probleem, de dedupe was
      het.** Een peer stuurt `?omit_members=true` (MSC3706, niet `partial_state`: Synapse stuurt en leest
      `omit_members`, gemeten in hun bron in de container van de operator) en wij korten de staat exact
      in zoals hun eigen `_get_event_ids_for_partial_state_join` doet — alle niet-member-state, het
      lidmaatschap van de joiner *zoals de kamer het al had*, en de heroes als de kamer geen naam en geen
      canonical alias heeft. Wat wél fout was: MSC4095 staat toe dat wat in `state` staat niet nog eens
      in `auth_chain` meegaat, en onze dedupe vergeleek `event["event_id"]` — maar kamers 11 en 12 dragen
      dat veld niet (de id is de hash over de bytes), dus de vergelijking matchte niets, stil, in precies
      die versies waar de keten het grootst is. `TestSendJoinHandsOverEveryAuthEventItCites` meet 8 events
      die dubbel in beide secties stonden, en 0 na de fix; de dekkingstoets blijft groen, en dat is
      waarom de trim veilig is. De tweede helft zat in `auth_chain`: die werd gelopen vanaf de staat
      *ná* het opslaan van de join, dus droeg hij het lidmaatschap van de joiner zelf — precies wat
      MSC3706 buiten de deur belooft te houden. Synapse berekent de keten vanaf de staat vóór de join;
      `authChainForAnswer` doet dat nu ook en beide antwoordvormen beschrijven daarmee één moment.
      **Groen bij Complement: `fed 1 green, 0 red (1 results)`, run 47622895752** — de naam gaat van de
      blocklijst af, en de fed-telling kan bij de volgende volledige run met één rood omlaag.
- [x] **Derde volledige run, en de blocklijsten zijn weer een eerlijke spiegel** (run 47623677684 op
      `b5c5dda`): **csapi 89 groen / 15 rood / 2 skip van 106** en **fed 77 groen / 14 rood van 91** —
      de winst van vandaag is de fed-kant, waar `TestSendJoinPartialStateResponse` groen werd. Er staat
      géén enkele rode naam buiten een blocklijst, en de enige geblokkeerde naam die intussen groen is
      (`TestMessagesOverFederation`) gaat van `blocked-csapi.txt` af.
- [x] **Beide suites opnieuw gedraaid na de `v`-fix en de namen gedifd.** De served-kant
      las `since` waar specificatie en peers `v` zeggen, dus élke vraag om oudere historie kreeg de
      nieuwste honderd events — de eigen test vroeg ook `since=` en was daarmee instemming met de bug
      (docs/FINDINGS.md). Nu `v` gelezen wordt, kan een pagina verder dan honderd: 150 van 150 messages
      in één vraag, waar het eerst 100 van de 150 was.

## Handover of 2026-12-05 (vierde deel) — wat een federale join liet zien, en wat er gebouwd is

Het kanaal LatteTest draait federatief tussen lab.example.org en matrix.example.org: join in
0,557 s, berichten en `m.call.member` beide kanten op. De ruwe randen zijn gemeten in de log van de
partnerserver en staan in FINDINGS. Beide bouwopdrachten die daaruit kwamen zijn gemaakt:

1. **Zichtbaar antwoord op een uitnodiging** (e5700bb). `POST /rooms/{id}/invite` geeft per bestemming
   terug wat er met de uitnodiging gebeurde (`federated`, `queued`, `refused`, `failed`, `skipped`), de
   peer-antwoorden staan in `members[].federation`, weigeringen gaan naar de log mét room id, en
   `GET /_lattice/federation/queue` zegt wat er voor een bestemming in de wachtrij staat — inclusief
   een eventschets, want de wachtrij bewaart bytes en de `event_id` zit er niet in.
2. **MSC4140 (delayed events)** (deze commit). Lattice plant een event nu om het later te sturen:
   de unstable-routes die Element X werkelijk gebruikt, `org.matrix.msc4140.delay` op `/send` en
   `/state`, een `syd_`-handvat als antwoord, en restart/cancel/send-now per handvat. Een gepland
   event wordt bij het plannen door de kamerrules beslist én bij het versturen opnieuw — het is een
   event van deze afzender, geen bevoorrecht een. De achtergrondloop staat op
   `-delayed-events-period` (2 s).

Beide zitten in **v0.2.38**, dat live staat en de routes bewijsbaar doet (hierboven bij „Where the
live server is”). Wat er overblijft is kijken, niet bouwen: de operator opent Element X op een
Lattice-account en ziet of `restart` daar groen wordt (op matrix.example.org antwoordt die vraag
nu 401, elke ~50 s). Verder staat wat er al eerder stond: M4's announce-stap
(`m.device_list_update` voor geïmporteerde apparaten), de `uq_otk_user_device_key`-migratie, de
overnamesimulator van Element, levend bewijs van versleuteld berichten in
`!<room-id>:lab.example.org`, en MSC4354-stickiness op `/state`. Dat laatste is
geen vermoeden: Synapse leest `sticky_duration_ms` ook op
`PUT /rooms/{roomid}/state/{type}/{state_key}` (`synapse/rest/client/room.py`), Lattice leest hem
alleen op `/send`, en Element zet zijn beltaken op `/state`. Wat er dan stil verdwijnt is de claim
van de cliënt, niet het event — vóór de eerste echte bel meten wat een Lattice-account daarmee doet.

### Vijfde deel — de bel deelde zichzelf op in twee LiveKit-kamers (gebouwd in v0.2.39)

De veldtest zei het in één zin: Element meldt de verbinding „lost” terwijl Element X overgaat en
opneemt, en media komt nooit. Het is één letterteken. Onze tabel `live_kit_rooms` hield slot
`m.call#ROOM` voor dat kanaal, terwijl de state van hetzelfde kanaal `m.rtc.slot/m.call#room` houdt;
MSC4196 zet het letterlijke slot-literal van de bel-applicatie op `room` en de clients hier sturen nog
het oude (matrix-js-sdk's `CallScope.ROOM`). De LiveKit-ruimtenaam is een hash over (kamer, slot), dus
Element Web zat in `e8TV9ON+…` (door ons voor de oude spelling aangemaakt) en Element X in `0QotORou…`.
Twee kamers, één gesprek: niemand hoort iemand. En de verwijdering was ons eigen werk —
`livekit: removed Aa35tDz… : the room holds no m.rtc.slot event for this slot`, followed by
`reconcile removed 1 participant(s)`.

Op `main` en in v0.2.39: `CanonicalRTCSlotID` vouwt de spelling op elke rand waar een client-teken
binnenkomt of waar twee slot-id's worden vergeleken; `issueLiveKitToken` vraagt eerst of de kamer het
slot opende (geen schaduwruimten en geen token die de eigen webhook seconden later intrekt);
`rtcSlotOpen` eert een open slot onder beide spellingen, want een state key is niet te herschrijven; en
`RepairLiveKitSlotNames` vergeten bij het opstarten van de reconcile-loop de rijen die onder de oude
spelling zijn geschreven. Vier compat-tests, elk rood gezien tegen de code ervoor. FINDINGS heeft de
meting, de logregels en de les over `#` in een URL (ongecodeerd komt `m.call#room` aan als state key
`m.call` — zo werd dit gevonden).

**Wat de bel nog blokkeert is een keuze, geen gat (RTC-PLAN L8).** Beide clients hier schrijven hun
lidmaatschap als `org.matrix.msc3401.call.member` (state key `_<mxid>_<device_id>_m.call`, content met
`membershipID`, `scope`, `expires`) en nooit als MSC4143's sticky `m.rtc.member`; matrix.example.org
houdt er 35, geen enkele `m.rtc.member`. Lattice' poort eerde tot nu toe alleen die laatste, dus de
volgende weigering na de slotnaam is „no live m.rtc.member event in this slot names that participant”.
Optie A: die poort laat ook het legacy-event gelden (`membershipID` als member-id, `scope: "m.room"`
→ `m.call#room`, no leave, not past `expires`) — dat is wat „drop-in replacement” hier betekent.
Optie B: nieuwere clients eisen. De identiteit op de SFU is overigens al MSC4195-vorm: gemeten als
`base64(sha256(canonical ["@operator:lab.example.org", "@operator:lab.example.org:pj8QOet5T1"]))`, dus
(afzender, `membershipID`) uit het legacy-event. erbij: `/versions` van Lattice eindigt op `v1.11`,
dat van Synapse op `v1.17`.

### Zesde deel — „niet stabiel” was onszelf: de reconcile-past onthoofdde het gesprek elke minuut

Opnieuw de vraag „ligt dit aan lattice of aan de clients?” — en opnieuw het antwoord in ons eigen log:
drie deelnemers uit de **juiste** LiveKit-kamer, elke minuut, met
*„no live m.rtc.member event in this slot names that participant”*. De slotnaam van v0.2.39 werkte;
wat overbleef was de poort die alleen MSC4143' `m.rtc.member` kende terwijl deze clients
`org.matrix.msc3401.call.member` schrijven. Een poort die een dialect niet kent is geen strengheid
maar een ontkenning — vandaar reconnecting, connection lost en „wachten op media”.

**v0.2.40 bouwt RTC-PLAN L8:** sticky `m.rtc.member` blijft de primaire aanspraak; vindt die niemand,
dan leest de poort het legacy-event — kamer-lidmaatschap moet `join` zijn, een expliciete `leave`
eindigt het, `expires` telt vanaf `origin_server_ts` (het enige verloop dat de legacy-vorm kent), en de
SFU-identiteit wordt op beide wijzen herkend: MSC4195' hash en het platte `membershipID` dat de
staande dienst uitgeeft. Verbannen en vertrokken gebruikers gaan er nog steeds uit (per dialect getest),
en een claim die zijn eigen levenstijd voorbij is ook. Rood gezien tegen de code zonder die twee
controles; 498 tests en `golangci-lint` 0 issues.

Wat er overblijft is niet van ons (RTC-PLAN L9): de clients schrijven zelf nog geen `m.rtc.member`,
`webhook.urls` in `livekit.yaml` staat nog uit (aanzetten herstart de SFU), en `/versions` eindigt op
`v1.11` terwijl de partner `v1.17` antwoordt — een cliënt die op spec-versie poort in plaats van op
vlaggen, ziet ons als een server van vóór MatrixRTC.

### Zesde deel, toevoeging — er is een oudhedenboek: [LEGACY.md](LEGACY.md)

De vraag van de operator was niet alleen „maak het werkend”, maar „markeer welke legacy we uiteindelijk
hebben toegevoegd — ik ga actief chasen zodat het uit de clients verdwijnt en wij het later kunnen
afstoten”. Dat is [LEGACY.md](LEGACY.md): één rij per dialect dat deze server leest terwijl de
specificatie het niet schrijft — wat het is, de meting die het afdwong, waar het in de code lebt, wat de
exit is en **wiens** verandering die exit wacht. Rijen nu: L1 de legacy-call-lidmaatschapsclaim, L2 de
ongehashede SFU-deelnemeridentiteit, L3 de unstable-naam van MSC4354, L4 de unstable-vorm van MSC4140,
L5 de receipt-EDU-vorm die Synapse parsed, L6 de unstable path van sliding sync. Er staat ook bij wat
bewust níét is meegekomen (`/sfu/get`, de legacy-1:1-callstate, `LIVEKIT_FULL_ACCESS_HOMESERVERS`) en
een procedure om een rij te verwijderen: bewijs over dagen, de upstream-wijziging landt werkelijk, dan
reading + tests + rij in één commit, met in de release-notes wat er voor wie kapotgaat.

**Een rij is geen verhaal maar een tel.** L1 telt zijn eigen gebruik: `service.LegacyCallMembershipUses()`,
in de log („N call seat(s) so far rest on the legacy … claim”) en op `GET /_lattice/legacy` (admin-only,
naast `/_lattice/federation/queue`). `tests/unit/legacy_test.go` wijst een rij af die geen code noemt, of
code die er niet is — het boek kan dus niet stilletjes wegdriften van de bron die het beschrijft.
**Wat nog niet live is:** de tel en het eindpunt draaien nog niet op lab.example.org; daar is
v0.2.41 voor nodig, en pas als die een poosje draait zegt `uses = 0` iets. Een nul sinds de herstart
betekent alleen „geen gesprek sinds de herstart”.

**De zin voor het RTC-gesprek** (uit het boek): een homeserver die van MSC4195 de taak krijgt
„verwijder wie niet gerechtigd is”, kan alleen handelen op de state die jij schrijft — een server die
beide dialecten móét lezen, is een server die de schuld kan krijgen van een gesprek dat hij niet kon
zien. Het verzoek aan matrix-js-sdk en matrix-rust-sdk is dus: schrijf `m.rtc.member` (MSC4143) en laat
`org.matrix.msc3401.call.member` staan.

**Eigen test die onder belasting wiebelt, niet van vandaag.** `go test ./tests/...` verloor
`TestAKeyQuestionAboutARemoteUserIsAskedOfTheServerThatHoldsThem` (tests/federation/keys_test.go:293,
*„asking about a user on a server that does not answer reported no failure: {failures:{}}”*) in één run
waarin `golangci-lint` tegelijk draaide, en verloor een zuster-assertie op dezelfde plek (regel 375,
*„expected a JSON object, got <nil>”*) in een run tegen **ongewijzigde** main — dus niet van deze
wijziging. Solo slaagt hij 6× achter elkaar en het hele fed-pakket 2× daarna groen. Wat het patroon
vermoeden laat: de vraag aan een onbereikbare partner kent twee uitgangen (resolutie vindt niets →
niets te falen; verzoek mislukt → een `failures`-invoer), en onder belasting lijkt de eerste gekozen.
Te doen: die twee uitgangen uit elkaar halen en de test de verwachting laten kiezen die hij meet.

**Zelfde familie, nu in CI zelf** (run 47572362950, `tests`-job, commit `d301cdd` — een commit met
alleen docs): `TestADeviceListChangeTravelsToTheServerThatSharesARoom` verloor regel 337 met
*“expected a JSON object, got <nil>”*, dus `device_keys` bevatte géén invoer voor `@alice` nadat hs1 was
afgekoppeld — de peer hield dus **helemaal geen device-list** van haar, terwijl er twee veranderingen
aangekondigd waren. Lokaal is het niet te reproduceren (5× solo, het hele fed-pakket bij `GOMAXPROCS=2`
en `=1`, allemaal groen). Wat het verdacht maakt, is onze eigen keuze uit v0.2.35: een weigering kost het
ephemere deel (`DropEphemeral`) en **er wordt nooit opnieuw aangekondigd** — een peer die tijdens een
herstart één 400 gaf, houdt een lege cache tot de volgende verandering. De repareer-route die het
specificatie wel heeft (de ontvanger ziet een gat in `stream_id`s en vraagt `/user/devices/{user}`) kan
alleen werken als die peer dan bereikbaar is, en die test kapt hem juist af. Te bouwen: een
*pending-announcement*-set per bestemming — `(bestemming, gebruiker)` die bij een weigering vuil wordt en
bij de eerstvolgende geslaagde transactie naar die bestemming opnieuw meegaat — zodat “geweigerd” niet
“vergeten” betekent.

### Zesde deel, nog een toevoeging — `lattice set-admin`, want het boek had een lezer nodig

`/_lattice/legacy` staat live (v0.2.41, rev `1829e24`): zonder token 401 `M_MISSING_TOKEN`, een
onbekend pad geeft 404 `M_UNRECOGNIZED`, en een account dat geen beheerder is 403 `M_FORBIDDEN` —
gemeten met een wegwerp-account die daarna met `lattice remove-user` is opgeruimd.

**Wat die meting blootlegde:** op lab.example.org is één account beheerder, `@probe-2801:lab.example.org`
— een weggelopen proef-account — en `@operator:lab.example.org` is het niet. De regel „het eerste account
op een verse database is beheerder" is goed voor een lege server en fout in het veld: wie het eerst
registreerde, heeft de macht. Er was geen ondersteunde weg om dat te corrigeren, dus `lattice set-admin
<naam> [-revoke] [-yes]` bestaat nu (v0.2.42): idempotent („already …, nothing was written"), en het
intrekken wordt geweigerd als er dán niemand meer overblijft, want daar is geen self-service weg terug
uit; `-yes` schrijft het alsnog.

**De halve die een operator anders voor een bug houdt:** de vlag zit ín de access token (dat is wat een
endpoint antwoordt zonder per verzoek de database in te lezen), dus een toekenning bereikt een cliënt die
al ingelogd is pas bij de volgende login, en een ingetrokken beheerder leest met een oud token nog wél.
Beide kanten staan vastgepind in `TestAnAdministratorIsGrantedAndRevokedOnARunningServer` — een CLI die
tegen een draaiende server schrijft, met een token van vóór en een van ná de beslissing. De command says
so, opdat de eerstvolgende 403 niet als mislukte run wordt gelezen.

**Wat aangeboden en uitgesteld („misschien later”, 2026-12-05).** `/_lattice/legacy` noemt alle legacy,
maar meet er één: L1. De andere vijf rijen antwoorden `uses: -1` = „hier kijkt niets naar”, niet
„ongebruikt”. Drie kleine dingen maken het een meetinstrument in plaats van een lijst: (a) tellers voor
L3/L4/L6 (treffer op de unstable path, gebruik van de unstable parameter) en L5 (uitgaande receipt-EDUs),
(b) L1 omzetten van plaatsingen naar stoelen — de reconcile-past van elke minuut makes one live call run
the counter met ~120 per uur, dus „hoeveel calls" kun je er niet uit lezen, (c) de tellingen in een
tafeltje `legacy_usage(rij, telling, eerst, laatst)` zodat „al tien dagen geen uses" een besluit kan
dragen over een deploy heen. Eerder was ook al het idee om kloppen op níét-gedragen legacy (`/sfu/get`,
`/sfu/match`) als eigen rij met status *refused* te zetten: een client die daar nog aanklopt is het
sterkste argument in het RTC-gesprek, en nu verdwijnt dat in de 404-afhandeling.

### Zesde deel, nog een — een laat-joined persoon vraagt nu om de kamer die hij miste

Op de vraag wat een testpubliek als eerste raakt noemde de meting „omhoog scrollen in een gefedereerde
kamer is leeg". Oorzaak: `GET /_matrix/federation/v1/backfill/{roomId}` was hier een eindpunt dat
*beantwoord* werd en nooit *gevraagd* — `/send_join` geeft de state van een kamer mee, niet haar
verleden. Wie later binnenkomt, leest daarom zijn eigen join-event boven een stilte.

**Wat gebouwd is** (`internal/service/fedbackfill.go`, 505 tests, `golangci-lint` 0 issues): een
achterwaartse pagina die lokaal uitgelopen is, vraagt maximaal twee servers die de kamer delen,
gefromd op het oudste event dat deze server zelf houdt. Wat terugkomt gaat door dezelfde
ontvangstcontroles als een event dat hier werd binnengeduwd (een peer kan geen verzonnen of verkeerd
gehasht event witwassen door een antwoord op een vraag die wij stelden), wordt oudst-eerst opgeslagen,
en wordt ná de vulling opnieuw gelezen zodat de cliënt de langste pagina krijgt die nu kan.

Drie dingen die het *niet* doet, en waarom:
- **niet vragen als we het begin houden**: een server die de `m.room.create` van een kamer heeft, heeft
  haar begin; iedereen die dan toch wordt gevraagd, wordt om niets gevraagd.
- **niet de tegenwoordigheid van de kamer verplaatsen**: een backfill mag de bladeren
  (`forward_extremities`) niet laten groeien. Een blad wordt gepensioneerd door de *schrijfpoging die
  het aanhaalt* — en hier is die volgorde omgekeerd: ons eigen join-event (eerst geschreven) haalt een
  event aan dat nu pas wordt geschreven. Zonder reparatie eindig je met een blad per backfill-tak en
  bouwt het volgende bericht van deze server op al die bladeren, wat elke partner in een vork moet
  plaatsen. De reparatie is dezelfde die bij het opstarten voor álle kamers wordt gedaan, nu per kamer
  na een gelukte vulling. Rood gezien tegen een build zonder.
- **geen kennisgevingen**: die zitten in het bezorgpad, niet hier — iemand die een kamer binnenkomt
  mag geen honderd knocks krijgen voor gesprekken die vorig jaar eindigden.

Negatieve antwoorden worden een uur geloofd (per peer per kamer, in het geheugen): een client die naar
de bodem van een kamer bladeren vraagt dezelfde vraag per pagina, en een vergeten entry kost één
verzoek terwijl een duurzaam negatief bericht elke keer dat de kamer op die peer groeit ongeldig zou
moeten worden — precies het feit dat deze server niet kan zien.

**Wat er nog niet is:** `get_missing_events` blijft de andere vraag (het gat *tussen* twee punten);
deze vulling loopt vanaf ons oudste event achterover. Een kamernaam- of tijd-sprong
(`timestamp_to_event`) wordt wél beantwoord maar nog niet gevraagd.


---

## Handover of 2026-12-05 (derde deel) — de federatie-queue stond stil

Uit het veld: een uitnodiging kwam aan, het kanaal verscheen onversleuteld bij de ontvanger, en
berichtjes haalden de andere server niet. De oorzaak was geen ontbrekend eindpunt maar de wachtrij
zelf, en het is in tweeën gefixt (release 0.2.35 en 0.2.36):

- **Een `m.device_list_update` zonder `device_id`** bestond niet in de specificatie (`Required: true`)
  en Synapse leest die sleutel als eerste: `KeyError: 'device_id'`, een 500 op de hele transactie.
  Hij werd.queueerd voor een gebruiker zonder apparaten — een CLI-account, een geïmporteerde
  account zonder sessies. Zo'n lijst is niets te melden; `queueDeviceListForPeers` weigert hem nu.
- **Een geweigerde transactie betaalt de ephemeral helft, niet de events.** `peerRefusedTheBytes`
  maakt weigering (de peer las het) van afwezigheid (vervoersfout, 501/502/503/504) onderscheiden;
  bij een weigering gaan de EDU's weg (`DropEphemeral`), blijven de events staan, en gaat de
  volgende poging zonder de vergiftring weg.
- **Een backoff mag niet weggegooid worden, en wordt het nu ook niet.** Een poging om nieuw werk
  langs de backoff van een openstaande transactie te leiden (`created_ts > outbound_txns.created` in
  `DueDestinations`) is er weer af: de specificatie kent één open transactie per bestemming, en
  `federation-flush` staat op één seconde, dus werd een dode peer per seconde bestookt terwijl hij
  elke plek in de pass van levende peers afpakte. `TestABackingOffSenderDoesNotKnockAgain` houdt
  vast wat wél geldt: geen `/send` tijdens een backoff, en beide events komen daarna aan.
- **Een `next_try` buiten het eigen plafond is geen keuze van deze server.** `HealBackoffs` zet bij
  het opstarten alles wat verder dan tien minuten in de toekomst staat weer Suitable; de live
  server had transacties met `retried in 20480000ms` (bijna zes uur) uit een eerdere jitter-bug.

Bewijs staat in `tests/federation/ephemeral_test.go`; elke regel was eerst rood gezien.
**Wat er nog open is voor dit verhaal:** de ontvanger moet zijn apparaatlijst van onze gebruikers
opvragen (`/user/devices/{userId}`) om de updates die hij nooit kreeg te herstellen, en een
uitnodiging die door een peer geweigerd wordt, is nog steeds onzichtbaar voor de uitnodiger — dat
staat als eigen regel in wachtrij A.

---

## Handover of 2026-12-05 — calling is in, and what a call still needs

Read this first, then the queue below. The 2026-12-04 handover further down keeps the numbers it
measured; only its two paragraphs about the tree and the live server are replaced by this one.

**Where the tree is.** `main`, pushed; local suites green: `go build ./...`, `go vet ./...`,
`gofmt -s -l` empty, `golangci-lint run ./...` 0 issues, **475 test names passing** (280 client-API
compatibility, 99 two-server federation, 96 offline unit; 327 subtests, 2 names skipped on purpose).
Counted as the top-level names of `go test ./tests/... -v`. CI (`.github/workflows/ci.yml`) runs vet,
gofmt, lint and `go test ./tests/...` on every push and pull request; `image.yml` publishes only on a
`v*.*.*` tag; the upstream Complement suite is `workflow_dispatch`-only on purpose (~6 min and ~110
containers against ~100 s).

**What this release is.** MatrixRTC calling over LiveKit, L1..L5 of [RTC-PLAN.md](RTC-PLAN.md): the SFU
is announced, tokens are signed with MSC4195's grants, MSC4354 sticky events carry a late joiner's
running session, a room is born with its `m.rtc.slot` open, the LiveKit room exists before a token is
handed out, the participant-joined webhook re-checks membership, and a reconcile pass clears the SFU
every minute. Legacy is out by instruction — no `/sfu/get`, no `rtc_foci`, no unstable twins — so a
client that still speaks the legacy flow finds no transport here and needs upgrading. L6 (MSC4140
delayed events, MSC4195's delegated leave) is deliberately not built; the plan says why.

**What three flags turn it on:**

```
lattice -livekit-url wss://livekit.example.org -livekit-key <key id> -livekit-secret <secret>
```

The mechanical environment spelling (`LATTICE_LIVEKIT_URL`, `LATTICE_LIVEKIT_KEY`,
`LATTICE_LIVEKIT_SECRET`) works too, which is how a container is configured. A key and secret without
a URL is a refused start, not a half-running server: clients would be handed an address nobody gave
them. Nothing else in the deployment changes, and with the three variables absent the RTC routes do
not exist at all — which is the switch that turns calling off.

**What was measured rather than trusted**, on the operator's own SFU before any of it shipped:
`roomAdmin` alone cannot create a LiveKit room and `roomCreate` alone cannot list or remove
participants, so the homeserver's own API token carries both; `CreateRoom` is idempotent; and "that
participant does not exist" is `{"code":"not_found"}`, not `participant_not_found`. Without that probe
the feature would ship signing tokens all day and creating no rooms. FINDINGS.md, "Measured against the
running SFU".

**Where the live server is.** `v0.2.38`, deployed on `operator@host.example.org` (`the deployment host`) 2026-12-05
13:10 — image `ce2b72d18ff1`, its `org.opencontainers.image.revision` label naming `31edd32` (the
commit the tag points at), `NRestarts=0`, and the rollback image `6f6a205ceb23` (0.2.37) kept on the
host. Calling is on against the same SFU with the same key id; `/_matrix/client/versions` advertises
`org.matrix.msc4140` and both new surfaces answer 401 `M_MISSING_TOKEN` rather than 404, which is how
a registered route shows itself to somebody without a token. It carries over 0.2.37 the two things
this handover is about: the invitation that answers per peer, and MSC4140.

The live round trip of MSC4140 was run against the running server with the probe account
`@probe1205d:lab.example.org` (room `!<room-id>`, kept): schedule → `syd_…` and no
`event_id`; read back with both name pairs; nothing in the timeline while it waits; `restart` holds it
past its first due time; `send` delivers it into the timeline; the handle then answers 404; a second
event scheduled at 2 500 ms **arrived by itself** seven seconds later with nobody touching it, which
is the timer loop; `/send?org.matrix.msc4140.delay=…` schedules; 999 999 999 ms answers 400
`ORG.MATRIX.MSC4140_DELAY_TOO_LARGE`; `delay=0` answers 400 `M_INVALID_PARAM`.

What that does *not* settle is the client: Element X on a Lattice account is the operator's own look.

**What was live before this.** `v0.2.33`, deployed with calling
enabled against `wss://sfu.example.org` and the operator's key id `APIredacted00001`; the pair's
acceptance was checked against the running SFU before the release, and its secret lives only in
`~/.config/lattice.env` (mode 600) on that host — never in this repository. Deploy steps unchanged:
`podman pull` the pinned tag **and** `:latest`, then `systemctl --user restart lattice.service`; a
restart alone does not pull. The previous image stays on the host for rollback.

**What a live run on it said.** Two accounts created with `lattice add-user`, a room, a token, a
simulated SFU webhook signed with the operator's real key pair: `/rtc/transports` announced
`{"type":"m.livekit","url":"wss://sfu.example.org"}`, `m.rtc.slot` was in the room from birth
(`{"application":{"type":"m.call"},"status":"open"}`), the LiveKit room existed on the SFU before the
token was answered, `sticky.events` carried a member event with a positive remaining duration, a
non-member was refused with `M_FORBIDDEN`, and a webhook signed with another secret was refused. It
also found two defects, both fixed in v0.2.33 and described in FINDINGS.md. The probe accounts were
deactivated afterwards; the two probe rooms stay, because a Matrix room cannot be deleted.

**What an invitation to another server said (v0.2.34).** The first real attempt to call across the
matrix failed before the call: inviting `@operator:matrix.example.org` into a room hosted here produced no
invite popup at all, and opening that room by its link answered `MatrixError: [500]`. Three wire-level
faults, all this server's, all named by the operator's own Synapse: an invite event handed over with an
`event_id` inside it, which room version 11 has no such field for and Synapse refuses as
`400 Invalid event JSON`; a `/v1/invite` fallback that ran after *any* failure and reported its
`Missing params: ['type','depth']` in place of the refusal that had actually happened; and a
`/v2/send_join` that sent no `auth_chain` once it trimmed the member list, so Synapse dropped all ten
events of the real join for want of the room's create event and then answered its client with a 500 of its
own. FINDINGS.md, "What a peer is handed has to be valid for the room's version", and
`tests/federation/wireshape_test.go`, which reads the bytes a peer receives and was seen red against each
fix reverted one at a time. A room whose invite is stuck needs no repair: inviting the same person again
writes a fresh invite and ships it again, because a refused push never changed the local membership.

The decline that followed behaved too, and its report was worth recording: the first decline went out
as `make_leave` 200 and `send_leave` 200 and their database says `leave`, while two later presses of the
same button answered `500` from an assertion inside Synapse on a room it never joined. FINDINGS.md, "A
decline that arrives twice dies inside Synapse, not here".

Proven on the live pair rather than hoped: a probe account hosted here invited `@operator:matrix.example.org`
into `#rtc invite probe` (`!<room-id>:lab.example.org`), and Synapse answered
`PUT /_matrix/federation/v2/invite/… 200` where an hour earlier it had answered 400 — then wrote
`synapse.handlers.sync: User membership change between getting rooms and current token:
@operator:matrix.example.org invite !MdScr2Ff…`, which is the sentence that means a client shows the
invitation. Three probe accounts were made for this (`probe1205b`, `probe1205c`, `probe1205d`) and three probe
rooms came with them - `#rtc-invite-probe` `!<room-id>`, `#rtc invite probe`
`!<room-id>` and `#rtc probe 2` `!<room-id>`, all on
`lab.example.org`. `probe1205b` is deactivated already; `probe1205c` and `probe1205d` are there for
the operator to keep testing invites, joins and calls with, and `lattice remove-user <name>` clears one
when it is done. A Matrix room cannot be deleted.

**What a call still needs** is the one gate this repository cannot pass: M1 — two accounts, one
browser each, real Element Call against the real SFU, audio both ways, a late joiner seeing the person
already talking, a ban ending it. `deploy/livekit/README.md` is the operator's half, including the
port table whose UDP+TCP row is the usual cause of "joined, no audio". Two further things are
deliberately not done: the operator's `livekit.yaml` has no `webhook.urls`, so membership is enforced
by token expiry and the reconcile pass rather than at the join itself (pointing it at Lattice means
restarting the SFU, which drops any call in progress — asked, not assumed), and MSC4140/MSC4195
delegated leave (L6) is unbuilt, so the deadman switch stays in the client.

The import feature's open items from 2026-12-04 are unchanged and still listed there: M4's announce
step, the `uq_otk_user_device_key` migration, a room's past, and the Element-side takeover checklist.

## Handover of 2026-12-04 — the state before calling

Kept because it names the numbers measured that day and the two standing notes below. Nothing there is
a guess: every number was rerun then and every claim names the file it lives in.

Two standing notes for whoever deploys next. The log's noise is a peer backlog rather than a fault of this
server — `peer-b.example.org:8448` refuses connections, and `matrix.example.org` answers `M_UNKNOWN: Error
handing EDU of type m.device_list_update` (163 in a day), which is the same EDU the import's announce step
owes, so treat that line as evidence for the open item below rather than as unrelated chatter. And nothing
about a takeover of `matrix.example.org` happens from this deployment: the live Lattice has no import source
configured, and `docs/MIGRATE.md` is written for the operator to run it.

**What this release is.** One feature: `lattice import-synapse`, built as ten steps in
[IMPORT-PLAN.md](IMPORT-PLAN.md) and run from [MIGRATE.md](MIGRATE.md). What came before it — the `/messages`
token rule, receipts keyed per thread, MSC3771, device-key validation, the nested room summary, power levels
at 0, and the CI gate — is in `git tag -n v0.2.30`.


### After the merge: what the import feature still owes

All ten steps of [IMPORT-PLAN.md](IMPORT-PLAN.md) are on `main` and live in `v0.2.31`, rehearsed against
the operator's live Synapse — including `rooms`, the section the acceptance criterion asked for (*no
re-login, and still in their channels*): memberships, each room's current state as the source's own bytes,
and every member's row so a message has somewhere to go. The code is in `internal/synapseimport/`
(`read*`/`write*` per section, plus `verify.go`), `internal/cli/import_synapse.go`, and the fixtures in
`tests/fixtures/synapse.go` and `keys.go`. Three things are still open, in the order that unblocks a
cutover:

1. **M4's announce step** — queue `m.device_list_update` EDUs for the imported device keys, behind an
   exported hook on `*Service` and a `-no-notify` escape, then the two exit criteria that wait on it:
   a second Lattice re-querying an imported user and getting the imported keys, and a cross-signing
   chain verifying in Element from a fresh device. Until then the keys are correct and unannounced,
   and every run says so.
2. **The `uq_otk_user_device_key` migration**, so a one-time key and a fallback key may share an id.
   The import currently gives the id to the pool and reports the fallback it left behind — 7 of 20
   fallback keys on the live source — which is honest but is a hole in the storage, not in the import.
3. **Past events**, so that scrolling up in a migrated room is not empty (queue `import-synapse` below).
   The runbook says this out loud before the cutover, which is the right place for it — but the room's past
   is the one thing a migrated person will notice first.

And one thing no test in this repository can do: the lab takeover with Element on the operator's side —
old password, no re-login, rooms present, SSSS unlock and key-backup restore on a new device, cross-signing
verified. `docs/MIGRATE.md` §4 and §5 are written as that checklist.

Two more things stand between this and the criterion being *observable* rather than probable, both
open in the queue below: a migrated room opens empty when the person **scrolls up** — reading an event
by id works, asking a peer for a room's past does not — and the `receipts` section is still reported
rather than written, so unread badges start flat.

Everything else in the plan that is not checked is stretch (M9) or an exit criterion that needs a
second pair of hands. The rehearsal procedure is in [MIGRATE.md](MIGRATE.md): a consistent copy with
Python's `sqlite3.Connection.backup` over a `mode=ro` connection, a throwaway `-db`, and the copy, the
throwaway and the binary deleted afterwards, because a Synapse copy holds password hashes and live
tokens.

### Next: MSC3023 wherever history is read (the item that is written, not started)

`m.ignored_user_list` is applied in `/sync`'s timeline and to invites. It is **not** applied to
`/messages`, `/context`, `/search`, `/relations`, sliding sync, or the thread digest, so a reader who
blocked somebody reads their words again through five other doors. The expectations are already a test:
**`tests/compat/ignored_reads_test.go`, skipped, every assertion seen red against today's server**. Drop
the two `t.Skip` calls and it is the work list.

The specification (`v1.12`, *Ignoring Users*) says:

- "the client will no longer receive events sent by that user, **with the exception of state events**";
- "**Servers must still send state events sent by ignored users to clients**" — state events as such,
  not merely the ignored user's own membership;
- "Servers must not send room invites from ignored users to clients." (done);
- and for MSC3856 threads: the `count` "does not include events sent by ignored users", with
  annotations worded the same way.

That makes the current rule in `internal/service/sync.go:284` (`ignored[event.Sender] && event.Type !=
matrix.TypeMember`) both incomplete *and* too strict: it hides an ignored user's non-membership state,
which the specification forbids hiding. The fix is one shared filter, then the places that read:

| Place | What to do |
|---|---|
| `internal/service/userdata.go:154` (`ignoredUsers`) | grow the map into a named type with `allows(event *persist.Event) bool` = `!ignored[sender] \|\| event.IsState`, plus `keep(events)`; one rule, one home |
| `internal/service/sync.go:284` | use it — this is the half that becomes *less* strict |
| `internal/service/history.go` `History` | after `gate.keepReadable`, before the `HistoryBound` cap; pagination cursors stay the window's own, as the MSC2675 comment there already insists |
| `internal/service/history.go` `EventContext` | the `before` and `after` blocks; the centre event is named by id and stays, or the read turns into a 404 |
| `internal/service/history.go` `Relations` (~430) | filter after the `next` cursor is taken, for the same reason |
| `internal/service/search.go` (~155) and `searchjson.go` `SearchSpec` | add to the existing MSC2675 `kept` loop — a hit *is* the event |
| `internal/service/slidingroom.go` `slidingEvents` (~296) | sliding sync is a sync: "the sync API for all clients" |
| `internal/service/sync.go:456` `annotateThreads` | excluded from `num_events`, from `latest_event`, and from `current_user_participated`; it needs a `ctx` (seven call sites) |

Also unconfirmed and cheap to check while there: `TestThreadedReceipts` (Complement, still red after its
subject was answered) and `TestNetworkPartitionOrdering` (red once; see `docs/COMPLEMENT.md`) both need a
hand-run of the upstream suite, which means a machine with a container engine —
`make complement COMPLEMENT_RUN='TestThreadedReceipts'`, or the dispatched CI job.

**New plan of 2026-12-04, wanted by the operator, nothing built yet**: [IMPORT-PLAN.md](IMPORT-PLAN.md) —
`lattice import-synapse`, importing one account out of a Synapse database (password hash, devices, device
and cross-signing keys, SSSS account data, key backup, push rules and pushers) as an operator command next
to `add-user`. It is written out to M1..M8 with exit criteria, a Synapse-table-to-Lattice-model mapping
read from Synapse's own schema, and the two places it goes quietly wrong: a Synapse bcrypt hash is made
over `NFKC(password) + pepper` at cost 12 while Lattice hashes the raw password at cost 10 (so a verbatim
import needs a scheme marker and a login path that rewrites on first success), and a peer that has cached
this domain's device list will not re-query a *lower* stream position (so positions are always Lattice's
own and the outbound device-list position starts above what the source published). Six decisions there are
the operator's, listed under "Open, needing the operator" — sources, driver vs separate binary, password
default, `-force`, receipts depth, per-account vs `-all`.

Two harness facts from the same day, both in `docs/FINDINGS.md`: the host that serves
`lab.example.org` is reachable from this jail as `operator@host.example.org` and podman works *there*
(`ssh -F /dev/null` is required, the system ssh config has an untrusted file), and deploying a release
means `podman pull` *then* restart, because `lattice.service` is a quadlet unit pointing at `:latest` and
no restart pulls.

The import plan is now measured rather than proposed. The Synapse to export from was read on the host
(read-only, live): `ghcr.io/element-hq/synapse:latest` = 1.165.0, `database: {name: sqlite3}`,
`homeserver.db` 267 MB + 5 MB WAL at `/srv/matrix/synapse/db/`, schema version 95, and
`server_name: "matrix.example.org"` — a *different domain* from this Lattice's `lab.example.org`. So
SQLite is the only source (no new dependency, no separate binary: the command goes in `internal/cli`), the
6 accounts and their per-section row counts are recorded in `docs/IMPORT-PLAN.md`, all hashes are `$2b$12$`
with **no pepper configured**, and `device_lists_stream` stands at 1210. That last pair matters twice: the
login rewrite must keep the source's cost 12 rather than Lattice's default 10, and the domain difference is
the one open decision left — takeover of `matrix.example.org` (M4/M5's crypto is the point) versus a new
identity there (signed material cannot cross, and the feature is password + profile + push + filters +
unsigned account data).

**The import plan is finished as a data migration, on branch `import-synapse`: M1 (the report), M2
(the account and its profile), M3 (the password), M4 (devices and key material), M5 (account data,
the SSSS secrets, and the key backup), M6 (push: the rules and the endpoints), M7 (saved filters, and
the access tokens that keep a person signed in), M8 (`-verify` and [MIGRATE.md](MIGRATE.md)). Every
data section the plan promised is written and every one of them has been run against the live
Synapse. What is left is reach (M4's announce step), one unique index, and merging the branch.**
`lattice import-synapse -source <copy> -user|-all [-dry-run] [-only <sections>] [-sessions]
[-password verbatim|reset:<pw>|lock] [-force] [-yes]` reports a Synapse's accounts and then, in a
takeover, writes the ready sections. Identity: flags, creation timestamp, display name, avatar.
Password: the hash carried over and marked, so the login path checks it in the form Synapse made it
(`NFKC(password) + pepper`, rewritten on first sign-in at the *source's* bcrypt cost); the markers on
`persist.User.PasswordScheme` are `synapse` while a pepper is needed and `nfkc` afterwards, so a
migrated password does not become spelling-sensitive, and a test pins that the NFKC rule does not
widen what authenticates an account Lattice created itself. Keys: devices, device keys, the three
current cross-signing keys, the one-time pool and fallbacks — with the signatures the source kept in
their own table merged into the key objects (that is what keeps devices marked as trusted), every
stored object verified against its own self-signature, superseded rotations and hidden dehydrated
devices left behind, and a run whose positions start above the **1211** the source published under
this same domain. Writes need a takeover (`-server-name` is one of the source's domains); an account
of another domain, an existing account without `-force`, and an account in `erased_users` are each
skipped with the reason; a fresh `-db` path is created, which is the setup path.

Rehearsed against the real Synapse into a **throwaway** database each time (production untouched;
copy, throwaway and binary deleted afterwards): `@bot-b:matrix.example.org created: identity, keys
(3 devices, 1 device keys, 3 cross-signing keys, 49 one-time keys, 1 fallback keys, 1 signatures
merged in)`, with the stored device key differing from the source's bytes only in its `signatures`
block, the merged signature equal to the source's row, and positions starting at 1212. M5 and M6 rehearsed
with the account that has the most to lose, `@operator`: 28 global and 26 per-room account-data rows
byte-identical, 7 secret types named, 24 room-scoped types kept for rooms this server has never seen,
the deleted backup version skipped and counted, and all **1899** sessions of the current backup
identical in room id, session id, index and ciphertext — with the `auth_data` signed by the master key
M4 imported, so the client will accept it. M6: 11 room mutes in the source's own order and both
pushers with their gateway URLs, laid over this server's 20 default rules — with the two source rows
that hold `actions='[]'` read as saying nothing, because the first rehearsal had copied them and
silenced `.m.rule.message` while reporting success. M7 ran the whole command end to end and then
started a server on the result: a token the person's client received from Synapse (`syt_ZW5p…`)
answers `/account/whoami` with their MXID and device id, syncs, and is refused after `/logout`. The consistent copy for such a rehearsal is made with
Python's `sqlite3.Connection.backup` over a `mode=ro` connection inside the container; `cp`ing a live
WAL database is not a snapshot.

**Two things M4 owed and did not do.** (1) *Announcing*: the keys are stored, no `m.device_list_update`
EDU is queued, and the run says so — it needs a small exported hook on `*Service` because the importer
is a CLI over a `persist.Database`. (2) *The federation and Element exit criteria* (a second Lattice
re-querying the imported keys; the chain verifying in Element) wait on that or on a live peer.
**One Lattice bug surfaced on the way, still open:** a device's one-time pool and its fallback keys
come from two olm counters that both start at zero, so the same key id appears twice, while
`one_time_keys` keeps both kinds under `uq_otk_user_device_key (user_id, device_id, key_id)` — the
second write silently converts an available key into a fallback one. The importer gives the id to the
pool and reports the fallback it left; the durable fix is a unique key that includes `fallback`, which
is a migration, not an import detail.


**How to work here** (unchanged, and `docs/FINDINGS.md` has the long version): one commit per coherent
thing with a message that says *why*; tests in `tests/compat`, `tests/federation`, `tests/unit` — never
next to the code; amend a test that pinned old behaviour rather than loosening it, and write the reason
above the assertion; docs updated in the same commit; never run Complement from this jail (podman cannot
make a namespace), and `systemd-run --user` is the documented escape when a run is really needed.

## The idea, and the way of working

The goal has not changed since the first commit: a drop-in implementation of
https://spec.matrix.org/latest/ in Go on SQLite, small enough that one binary and one
file are a homeserver. The method is what makes it checkable: **implement an endpoint,
add its functional test, see whether it behaves, move on** - tests never sit next to the
code they test, so "which endpoint is already covered?" has an answer (`make endpoints`).
A holistic user-script test - account, room, message, upload - was added later and lives
in `tests/compat/user_script_test.go`. Phases (bare POC, everyday endpoints, the E2EE key
layer, federation) are complete or described by the steps below; the old PLAN.md is gone
because it said nothing these steps do not.


## Where the server stands (measured 2026-11-20)

| Measure | Now |
|---|---|
| `make build vet` | clean, `make lint` **0 issues** (2026-11-28, golangci-lint 2.x — the seven quickfix-style findings of the 2026-11-20 note were closed since). For a session started from a service unit: `golangci-lint` lives in `~/go/bin`, which is not on that PATH, so `export PATH=$PATH:$HOME/go/bin` before `make lint` or it fails its own preflight |
| this repository's own tests | **415** counted here — 236 client-API compatibility, 96 two-server federation, 83 offline unit (`go test ./tests/<pkg> -list '.*'`, all green on 2026-12-04: compat 122 s, federation 55 s, unit 0.5 s, and the same 415 green on a GitHub runner in `ci.yml`). The count before this was the 411 of 2026-12-04 earlier the same day: the four `/messages` token-rule names are new. A tally is only honest when somebody reruns it. `internal/matrix` adds its own test functions, which this count has never counted |
| Complement `tests/csapi` | **84 green of 106**, 2 skipped, in 345 s on v0.2.18 (2026-11-25; 338 s on v0.2.17, 340 s on v0.2.16). Two names less red than the 2026-11-20 tally: `TestPushSync` passes since the push rule set travels as `m.push_rules` account data, and `TestSearch` passes since `/search` speaks the specification's body and answer. The other 20 names are the same list, so the red list is stable rather than lucky. It could not be run to completion before 2026-11-18, see [COMPLEMENT.md](COMPLEMENT.md) |
| Complement server-server (`tests`, not `tests/federation`) | **78 green of 91**, 13 red — re-measured 2026-11-20 for the first time since 2026-11-04, and the 13 are name for name the names recorded then, so the number was stale but honest. 338 s of own time; run beside the client-API suite it costs nothing extra, see `make complement-both` |
| the author of smaltino's core lab tests | **72 of 89** on v0.2.27 (measured 2026-11-27 in that lab: own build of the tag, fresh database. One of the 17 that fail is a verification test that fails only inside the full round and passes 3 of 3 on its own — seen three rounds running, on v0.2.25, v0.2.26 and v0.2.27, and counted by its author as load rather than as a bug, which makes **73 of 89** the honest number. The run before it: 61 of 82 on v0.2.18, 62 on v0.2.19, 52 on v0.2.20 — the release that made a rule set readable and every notification silent, 64 on v0.2.21, 70 of 88 on v0.2.22 after three CarPlay read-aloud tests were added, 70 on v0.2.23, 71 on v0.2.24 for `kind: null` deleting, 72 of 89 on v0.2.25 for the sync loop, where the lab added an idle control of its own: a minute after a restart must be quiet, and it was three times out of three against 2.845 room-list requests on v0.2.23, and the browser page after a reload was quiet against 4.383 — with the extension connection making two requests, the floor a 30 s timeout sets; 71 on v0.2.26 for the invite knock, which is that 72 minus `pausing_in_the_middle_of_syncing_loses_nothing`, and 72 of 89 — 73 counting that flake — on v0.2.27 for the delivery fix, where the pause test passed three times on one database, each round in 22 s, and the idle control stayed green, so the sleep held). It is a client suite for web, Android and iOS written against a homeserver contract, so a feature counts only when an app can use it — which is how a pusher that was stored and never contacted hid from every measure above. Nothing in this repository produces this number, and its 17 failures name other subjects (room settings, spaces, threads, upgrades, devices, verification) — the four of this week are closed: delivery to a gateway, the invite knock, the sync loop that never slept, and delivery after a cancelled long poll |
| endpoints | **180 of 234** indexed routes implemented, 44 routes the index does not name (`make endpoints`, unchanged on 2026-11-20) |
| spec | target v1.19 (the endpoint index it is built from), room versions 1-12 understood, new rooms default to v11; `/versions` advertises v1.0-v1.11 — see queue A |
| release | **v0.2.43** tagged 2026-12-06 op `5f74164` — `image.yml` run `47619202555` published `0.2.43`, `0.2` and `latest` ( beide architectureën) en **de live server draait hem**: `/_matrix/client/versions` zegt `server_version: "Lattice/0.2.43"`, het image-label `org.opencontainers.image.revision` noemt `5f74164`, `NRestarts=0`, `active/running`, en het rollback-image `1397583bc800` (= 0.2.42) blijft op de host. `lattice set-admin tim` meldt „already an administrator” — het beheer zit er dus op; een token vóór die toekenning heeft het nog niet, dus `/_lattice/legacy` vraagt om een nieuwe login. Wat het brengt boven v0.2.42 (v0.2.31 tot en met v0.2.42 staan in de handover-secties hierboven): **een late joiner leest de kamer die hij bij is gekomen** — `/messages` vraagt oudere historie op bij een peer, en blijft vragen zolang de cliënt er meer vroeg; de vraag komt van de verre kant (parents die onze eigen events noemen en die we niet hebben), want „we houden `m.room.create`” zei niets over de boodschappen. En de `/backfill` die *wij* antwoordden, las `since` waar specificatie en peers `v` zeggen — dus élke vraag om het verleden kreeg de nieuwste honderd events, inclusief het event dat de vrager net noemde. plus `lattice set-admin` en `GET /_lattice/legacy` (docs/LEGACY.md). Gemeten: Complement `e3fcff1` op `33bca47` — csapi 89 groen / 15 rood / 2 skip van 106, fed 76 / 15 van 91, en **`TestMessagesOverFederation` groen**; eigen tests 506, `go vet`, `gofmt -s`, golangci-lint 2.15.0 netjes. Open gelaten en gemeld: een geweigerde device-list-aankondiging wordt nooit opnieuw aangekondigd (de wiebelende toets in `tests/federation/keys_test.go`). Eerder in die reeks: **v0.2.30** tagged 2026-12-04 — `ghcr.io/enimatek-nl/lattice` publishes `0.2.30`, `0.2` and `latest`, both architectures, from `.github/workflows/image.yml`. `image.yml` run `47355688515` published it in 2 minutes (both architectures), `ci.yml` run `47355681514` is green on `e80fe62`, and the registry answers `linux/amd64` + `linux/arm64` for `0.2.30`. **The live server runs it**: `/_matrix/client/versions` answers `server_version: "Lattice/0.2.30"` through Caddy, `/_matrix/federation/v1/version` answers `0.2.30`, `NRestarts=0` and no panic in the log, and the image's `org.opencontainers.image.revision` label names `e80fe62` — the commit the tag points at. Restarted by reaching the host (`the deployment host`), where `lattice.service` is a quadlet unit; see the handover above for the read-back, the rollback image id, and the two peers that have been refusing delivery for longer than this release. What it carries over v0.2.29: **the timeline reads by what a token means, and receipts, unread counts and device keys stop being guesses.** Concretely — a `/messages` token names an event, a backward walk starts at it and a forward walk starts past it, which also closes a forward cursor written as *position + 1* that lost a message every other page (`03a9057`); a receipt is keyed by (room, user, receipt type, **thread**) so an unthreaded and a threaded read of one event exist side by side and `/sync` sends one `m.receipt` per room and thread (`be496d2`); MSC3771 `unread_thread_notifications` counts per conversation, measured from what the reader actually read — the furthest of the fully-read marker, `m.read`, `m.read.private` and the reader's own join — rather than from the sync cursor, with the counting bugs that surfaced while measuring it fixed on the way (`96d3bb3`); `/sync`'s room summary nests in the `summary` block clients look for, and lazy-loaded state carries the heroes' memberships (`b7403f0`); `/keys/upload` refuses an incomplete or impersonating device-key object and `/keys/query` answers a deviceless local user as `{}` rather than omitting them (`262e1f5`); federation `GET /event/{id}` names the moment (`aa0252e`); and a power level a room wrote as `0` is honoured as the lowering it is instead of reading as silence (`e000b93`). CI became a gate for the first time: `ci.yml` runs `go vet`, `gofmt -s`, `golangci-lint` and this repository's 416 tests on every push and pull request (~100 s), where before only the release pipeline built on a pull request. The upstream Complement suite ran there for a day and left: measured at ~6 min and ~110 containers per push against 83 s for our own tests, it is now a `workflow_dispatch` job, pinned to `e3fcff1`. That day paid for itself though: **`TestUploadKey`, `TestRoomSummary` and `TestThreadReceiptsInSyncMSC4102` passed** and left the block list, `TestThreadedReceipts` was confirmed still red after its subject was answered, and `TestNetworkPartitionOrdering` came back red once with the cause not established — both wait on a hand-run. Not re-measured: the overall Complement tally, because a container engine cannot be reached from this jail. Own tests: 416 passing, 2 skipped on purpose (MSC3023 across the read endpoints, written as a test with its inventory in the handover above). What v0.2.29 was: **v0.2.29** tagged 2026-11-29, the tag naming `aea3eb7` — `ghcr.io/enimatek-nl/lattice` publishes `0.2.29`, `0.2` and `latest` (the `image` workflow built both architectures in 2 minutes, run `46241492701`); the live server on the deployment host runs it (image revision `aea3eb7`, `NRestarts=0`) and `/_matrix/client/versions` answers `server_version: "Lattice/0.2.29"`. What it carries over v0.2.28, the scrambled-channel report on `#iaa`: **a room is read in the graph's order, and the leaves a new event attaches to are rebuilt from the graph**. Reading: every timeline sorted by the local arrival counter, which is graph order only while events arrive in graph order — measured in that room, 59 of its 73 timeline events claim a lower depth than the event that arrived before them. `events` now holds `TopoPos`, this server's own count, with the claimed depth only as the fallback where no predecessor is held, and the three timeline reads order by it. Sending, the worse half: `forward_extremities` retired a row only in the write that cited it, so every path storing an event beside that write left a phantom leaf — measured on a copy of the live database, 248 rows for four rooms, 156 of them citing-another-event and 89 outliers or rejected; in `#iaa` 19 of the 20 leaves a new event cited were superseded, so every message it sent claimed 20 predecessors and every receiving server placed it inside a fork. `RepairGraphLeaves` rebuilds the table on start (248 rows to 5, 0 stale, 0 outliers), a promoted outlier now advances the leaves, and leaves are read in the counted order. State that took on arrival is closed too (`stateTakes` compares graph positions, so an older join no longer resurrects a departed member), and an accepted inbound `/send` transaction names the peer, the events and the rooms. Rehearsed against a copy of the live database before deployment (569 events counted, 243 stale leaf rows dropped) and read back after it: the start log says `counted the graph position of 570 event(s) in 4 room(s)` and `rebuilt the recorded graph leaves: 224 leaf row(s) were stale`; `forward_extremities` now holds 5 rows for 4 rooms where it held 248, every event carries a counted position, and the two leaves left in `#iaa` sit at 381195 and 380221 — a new event attaches to two predecessors instead of twenty. Ordering that room's 370 timeline events by graph rather than arrival moves 355 of 370 positions. Not closed: the room still has two real leaves and closing a fork is state resolution. Two traps written down in FINDINGS: GORM omits a zero field from the INSERT, so a counter column needs `default:0` or its repair silently matches nothing (0 of 569 counted before, 569 after), and SQLite's `json_each` **errors** on a non-array, so a graph walk over `prev_events` is guarded by `json_valid` and given a covering index. The Complement tally is not re-measured: podman cannot make a namespace in this jail, so 84 green of 106 is still the v0.2.18 number. What v0.2.28 was: **v0.2.28** tagged 2026-11-28, the tag naming `7e4c25c` — `ghcr.io/enimatek-nl/lattice` publishes `0.2.28`, `0.2` and `latest` (the `image` workflow built both architectures in 2 minutes, run `46181009061`); the live server on the deployment host runs it (image revision `7e4c25c`, quadlet restarted: `NRestarts=0`) and `/_matrix/client/versions` answers `server_version: "Lattice/0.2.28"` and the room-list 500 the operator reported is closed: 61 `M_UNKNOWN: internal server error: record not found` lines on `POST /v4/sync` in the hour before the restart, none in the ten minutes after it (the request log holds failures only, and `sliding_sync_connections` for `@operator` had been stuck at `last_pos: 1999` since 19:02 UTC — the client had stopped asking). A fresh account on the live server: register, whoami, createRoom, send, `/v3/sync`, `/v4/sync` with the reported payload shape, `/pushrules`, logout — all 200. What it carries over v0.2.27, one fix in the sync subject: **a redaction of an event this server does not hold is not a fault**. `!<room-id>:peer.example.org` holds three `m.room.redaction` events whose `redacts` targets are absent from `events` — read from a copy of the live database — and `slidingRedactions` wrapped that storage miss in `matrix.ErrInternal`, so `POST /v4/sync` answered 500 `M_UNKNOWN: internal server error` for `@operator:lab.example.org` on every request, one room taking a whole room list down. Absence is now read as absence: the target is skipped, which is what the `target == nil` guard on the next line already meant. New compat test `TestSlidingSyncSurvivesARedactionOfAnEventItDoesNotHold`, verified to fail the previous code at the first sliding endpoint it reaches; the classic `/v3/sync` never read that path. The Complement tally is **not** re-measured on this release: podman cannot make a namespace in this jail, so 84 green of 106 is still the v0.2.18 number. What v0.2.27 was: **v0.2.27** tagged 2026-11-27, the tag naming `79f76f6` — `ghcr.io/enimatek-nl/lattice` publishes `0.2.27`, `0.2` and `latest` (the `image` workflow built both architectures in 2 minutes, run `45995864172`); the live server on the deployment host runs it (image revision `79f76f6`, quadlet restarted: `NRestarts=0`, no error-severity lines in the first minutes) and `/_matrix/client/versions` answers `server_version: "Lattice/0.2.27"` with `v1.11` as its top version. What it carries over v0.2.26, in the sync subject the operator gave the go for: **a sliding sync answer counts as delivered when the client says so, not when this server writes it**. A long poll is answered the moment an event arrives; a phone that backgrounds itself closes the socket a breath later unread and asks again from the position it still holds — and that request was answered from the position the connection had advanced to itself, so the event fell between the two lines and was never sent on that connection again, with nothing in the answer to notice by. Measured with the lab's steps (a room past the window, the socket closed unread after 0 to 500 ms, six attempts): **4 of 6 attempts lost the event before, 0 after**, the room returning `initial: true` with `limited: true`. The rows still record what was last answered; `clampSlidingKnown` folds each room's `TimelinePos` and `TimelineCount` back to the highest position the request carried, which is the client's own statement of what it holds and already stored as `ack_pos`, and a room that had to be folded is sent as new to the connection. Two things this corrected rather than confirmed: `limited` was never missing from this server — those answers carried no room at all — and the release the lab blamed had only moved the timing, the same 4 of 6 on both binaries, which is why the old binary is measured before the new one is believed. The v0.2.25 restart probe and the quiet minute (two requests per connection per minute) still pass, so none of the sleep was traded away; new compat test `TestSlidingSyncRedeliversAnAnswerTheClientNeverAcknowledged`, verified to fail the previous code at all three assertions. The Complement tally is **not** re-measured on this release: podman cannot make a namespace in this jail, so 84 green of 106 is still the v0.2.18 number. What v0.2.26 was: **v0.2.26** tagged 2026-11-27, the tag naming `e224441` — `ghcr.io/enimatek-nl/lattice` publishes `0.2.26`, `0.2` and `latest` (the `image` workflow built both architectures in 2 minutes, run `45981059653`); the live server on the deployment host runs it (image revision `e224441`, quadlet restarted: `NRestarts=0`, no error-severity lines in the first minutes) and `/_matrix/client/versions` answers `server_version: "Lattice/0.2.26"` with `v1.11` as its top version. What it carries over v0.2.25, in the push subject the operator gave the go for: **an invitation reaches the push gateway of the person it invites**. Rules were never read for a membership event, and the reason was the recipient list — "each of the local users in the room (excluding the sender)" is a list the invited person is not on, while `.m.rule.invite_for_me` is about exactly that person. A membership event now adds its own `state_key` to the names that are asked; every other membership change walks the same road and stays quiet under `.m.rule.member_event`. Two numbers moved because they were wrong before: the unread count on a room's first message reads 2 rather than 1 (an invitation is an unacknowledged notification), and the notifications endpoint lists the invitation with a notify and a sound and no highlight, which is what v1.11 gives the rule. Four delivery tests picked the payload they assert by arrival order and had silently started reading the invitation instead of the message; they pick by event id now. Replay of the lab's steps against a real binary prints the body it sends (`.agent-work/v111/push-e2e.py`, scenario three): `type`, `user_is_target: true`, `content.membership: invite`, `room_name`, `sender_display_name`, the `sound` tweak — and no knock for a join about somebody else, with the message after it still knocking. Recorded rather than fixed: on an invite that arrives over federation the room name is only as good as the state this server holds, and the disclosure that a room name now travels to a third-party gateway for a room a person has only been invited to is written down in FINDINGS. The Complement tally is **not** re-measured on this release: podman cannot make a namespace in this jail, so 84 green of 106 is still the v0.2.18 number, and the lab's own core tally for v0.2.26 was not in yet. What v0.2.25 was: **v0.2.25** tagged 2026-11-27, the tag naming `f80a797` — `ghcr.io/enimatek-nl/lattice` publishes `0.2.25`, `0.2` and `latest` (the `image` workflow built both architectures in 3 minutes, run `45966894606`); the live server on the deployment host runs it (image revision `f80a797`, quadlet restarted: `NRestarts=0`, no error-severity lines in the first five minutes) and `/_matrix/client/versions` answers `server_version: "Lattice/0.2.25"` with `v1.11` as its top version. What it carries over v0.2.24, in the sync subject the operator chose: a sliding sync connection sleeps again. Both sliding tables embed `gorm.Model`, so their deletes were soft, and `ResetRooms` left every room row occupying its unique index while every read filtered it out — the next write updated the invisible row and the connection never learned that it had shown a room, so every request after a restart re-sent every room as `initial` and answered in 0.01 s instead of waiting: fifteen requests a second per device. Measured on the lab's own steps before and after: `0.01 0.02 0.01 0.01 0.02 0.02 0.01 0.01` seconds against `1.50 1.50 1.50 1.50 1.50 1.51 1.51 1.50`. And MSC4186's cancel-and-resend is honoured: a connection now accepts the position it is at *or* the highest position the client asked about, so cancelling an in-flight request to open a room no longer answers `M_UNKNOWN_POS` and forces a restart into that loop; a position one step further back is still refused. A sweep of the 37 models that combine soft delete with a unique index found no other delete like these three. What v0.2.24 was: **v0.2.24** tagged 2026-11-27, the tag naming `1aa84ce` — `ghcr.io/enimatek-nl/lattice` publishes `0.2.24`, `0.2` and `latest` (the `image` workflow built both architectures in 3 minutes, run `45962960421`); the live server on the deployment host runs it (image revision `1aa84ce`, quadlet restarted: `NRestarts=0`, no error-severity lines in the first five minutes) and `/_matrix/client/versions` answers `server_version: "Lattice/0.2.24"` with `v1.11` as its top version. What it carries over v0.2.23: the two corrections the lab's first run against v0.2.23 found in the week's own code. `kind: null` deletes a pusher — it had been read as a string, so the Rust SDK's delete fell through to the register path and replaced a working pusher with an empty http row, answering 200 with no URL left to deliver to; and a body that names `data` while leaving `kind` out is now refused instead of guessed at. The gateway request also carries what its field table lists and its example omitted: `room_name`, `sender_display_name`, `user_is_target`, no zero counts, and device `data` minus the `url` key. Still open in this subject, with the choice outstanding rather than the work: no membership event is judged against the rules, so an invite reaches no gateway. What v0.2.23 was: **v0.2.23** tagged 2026-11-27, the tag naming `f176470` — `ghcr.io/enimatek-nl/lattice` publishes `0.2.23`, `0.2` and `latest` (the `image` workflow built both architectures in 3 minutes, run `45958367423`); the live server on the deployment host runs it (image revision `f176470`, quadlet restarted: `NRestarts=0`, no error-severity lines in the first five minutes) and `/_matrix/client/versions` answers `server_version: "Lattice/0.2.23"` with `v1.11` as its top version. What it carries over v0.2.22: **push delivery** — this server now makes the `notify` request to the gateway a pusher names instead of storing the URL and never using it. Rules, pushers, notification rows and unread counts already existed; the request that leaves the process did not, so an app that is not open received nothing from this server on any platform — the lab's gateway counted 0 requests in 30 s. One request per recipient per gateway and format, delivered from a bounded queue by a worker so a dead gateway cannot hold up an accepted message: `event_id_only` stops at `event_id`, `room_id`, `counts`, `unread`, `prio` and `devices` (no `content`, no `sender`), a full pusher also gets `sender`, `type` and `content` with `default_payload` underneath, the pusher's own `data` travels whole, and devices that share a gateway and a format ride together. A gateway's answer is acted on: a `rejected` list or a 400 forgets the pusher, a 404 is a wrong URL and keeps it, 429/408/5xx and unreachable retry three times with doubling backoff and jitter, and giving up says so in the log. Seven compat tests, and the lab's repro replays end to end against a real binary (`.agent-work/v111/push-e2e.py`: the body and eleven checks). The Complement tally above is **not** re-measured on the last seven releases: docker was unreachable from the sessions that built them, so 84 green of 106 is still the v0.2.18 number. What v0.2.22 was: **v0.2.22** tagged 2026-11-26, the tag naming `9f6c4dd` — `ghcr.io/enimatek-nl/lattice` publishes `0.2.22`, `0.2` and `latest` (the `image` workflow built both architectures in 3 minutes, run `45852036462`); the live server on the deployment host runs it (`:latest` pulled, image revision `9f6c4dd`, quadlet restarted: `NRestarts=0`) and `/_matrix/client/versions` answers `server_version: "Lattice/0.2.22"` with `v1.11` as its top version. What it carries over v0.2.21: the seven deviations the whole-set audit found — `.m.rule.room_one_to_one` and `.m.rule.message` naming the event type instead of a msgtype glob, `notify` without sound or count on those and `.m.rule.encrypted`, `.m.rule.roomnotif` with its `sender_notification_permission` condition and notify-plus-highlight actions, `.m.rule.tombstone` highlighting, `.m.rule.suppress_notices` and `.m.rule.master` printing the empty lists the specification gives them — plus `TestPublishedDefaultRulesAreTheSpecificationsDefinitions`, which compares all eighteen definitions at once. Read off the live server after the restart: rule set version 5, zero enabled override rules published without conditions, and the seven audited rules holding exactly what v1.11 defines (`.agent-work/v111/live-check.sh`). The Complement tally above is **not** re-measured on the last four releases: docker was unreachable from the sessions that built them, so 84 green of 106 is still the v0.2.18 number. What v0.2.21 carried over v0.2.20: the three override rules published without conditions that silenced every notification on a Rust client. What v0.2.20 carried over v0.2.19: the content rule's `pattern` (ruma refused the whole rule set without it), `pattern` off the rules that are not content rules, the sound tweak on the mention rules, the `contains_display_name` condition, a `PUT` of a rule no longer wiping the fields its body does not name, and a repair pass that reaches accounts written before the rules. What v0.2.19 carried over v0.2.18: the four default override rules of v1.7 and later that were never seeded, the three condition kinds they need, and a start-time repair that gives those rules to accounts written before them |
| federation | live behind `-federation` (default off); one rulebook judges what this server signs and what a peer sends (step 20); keys of a peer that cannot publish its own are asked for at the key servers named by `-key-perspectives` (`matrix.org` by default) |

The 2026-11-04 tally of "95 green of 106" was not produced by one completing run — the package
never before completed, because `/messages` kept handing back an `end` at the start of a room and
`TestMessagesOverFederation` paged until the 40-minute ceiling. Two changes closed that (the
pagination answer saying when it is finished, and the Complement image no longer rate-limiting the
suite) and events now carry `unsigned.transaction_id` for the device that sent them; the number
above is what a single run prints. `TestTxnIdWithRefreshToken`, filed against the transaction ids,
was held up by `POST /v3/refresh` reading its token from the query string instead of the JSON body,
and is green since the same day. It also found the csapi tally was 15 names redder than this file
admitted, which is what the next section is for.

## What is red, and what each one is waiting for

`tests/csapi` (**22 red, 2 skipped**, first measured 2026-11-18 in the first run of this package that
finished, and reproduced name for name on 2026-11-20: 82 green, 22 red, 2 skipped in 409 s). Every name
now has a cause — the ones carried over from 2026-11-04 keep what they were waiting for, and the ten that
were labelled "not triaged" were each run **alone** and read on 2026-11-20 (the per-name table is in
[COMPLEMENT.md](COMPLEMENT.md), the measurements behind it in [FINDINGS.md](FINDINGS.md)):

| Test | Waiting on |
|---|---|
| `TestPresence` | a decision, not a gap — presence is stored and answered per user, never streamed (see [FINDINGS.md](FINDINGS.md)) |
| `TestRegistration` | registration detail the suite checks beyond password/dummy/token |
| `TestRoomDeleteAlias` | removing a non-canonical alias is gated on the canonical-alias power level |
| `TestRoomForget` | forgetting: what is dropped, and what a rejoin must find again |
| `TestDeviceListUpdates` | device-list change delivery at suite speed. "Passes on its own" is the 2026-11-04 note and it is unverified today: the name was not among the ten run alone on 2026-11-20, so treat it as a candidate rather than a known flake |
| `TestRoomImageRoundtrip` | media: URL previews / `POST /_matrix/media/v1/report` and the roundtrip the case asserts |
| `TestPowerLevels` | power-level corner the case pushes on |
| `TestLeftRoomFixture` | **answered 2026-12-04** — the one check away was the `/messages` chunk of a departed `joined`-visibility room, and it was the token rule: a backward walk now starts *at* the event its token names, so the page carries the reader's own leave and the two messages before it, while the same token walked forward stays empty. It waits on a hand-run of the suite to leave this table, since CI no longer runs Complement |
| `TestMessagesOverFederation` | **green 2026-12-06, run 47623677684 — leaves this table and the block list.** It needed two things: a backward `/messages` page that ran out locally had to *ask* a peer (`internal/service/fedbackfill.go`), and the `/backfill` this server answers had to read the parameter the asker actually writes (`v`, not `since`) — until that, every question about a room's past got the room's newest hundred events, the one the asker already held (docs/FINDINGS.md) |
| `TestUrlPreview` | `GET /_matrix/media/v1/preview_url` (and the report endpoint the roundtrip test also wants) |
| `TestUploadKey` | three corners, measured on a live server 2026-11-20: `/keys/upload` answers **200** to a `device_keys` object without the required `algorithms`/`keys`/`signatures` (want 400 `M_BAD_JSON`) and **200** to one whose `user_id` names a different user (want 400); and `/keys/query` answers `{"device_keys":{}}` where the case wants the queried user present as an empty object. **All three are answered since 2026-12-04, and the upstream suite said so the same day**: `TestUploadKey` passes in Complement's job (run 47337726714), so the name left `deploy/complement/blocked-csapi.txt` and runs in the blocking regression job on every commit. The two refusal cases are blacklisted on Synapse and Dendrite, so it is Lattice's own conformance rather than a shared behaviour |
| `TestSync`, `TestMembersLocal`, `TestPresenceSyncDifferentRooms` | `TestPresence`'s decision seen from `/sync`: `presence.events` is empty or absent, so a checker that waits to watch someone come online never fires. All three fail **alone** (2026-11-20), which retires the 2026-11-04 note that `TestSync` passes on its own |
| `TestRoomSummary` | was "no `summary` on a joined room in `/sync`" (triaged 2026-11-20). Answered 2026-12-04: the three values were computed and sent, loose on the room instead of inside the `summary` block the specification names, so a client looking for the block found a room that said nothing. See the queue entry; the upstream suite confirmed it the same day — `TestRoomSummary` passes in run 47337726714 — so the name left `deploy/complement/blocked-csapi.txt` |
| `TestPushRuleRoomUpgrade` | no global `account_data` section in `/sync` either, so the case never gets past reading the rules before the upgrade — the carry-over it is about is unexercised (triaged 2026-11-20) |
| `TestSyncTimelineGap` | **its subtests pass**; the `limited` flag this name stood for is closed. The parent is red because the mock federation server (`UnexpectedRequestsAreErrors=true`) is asked `GET /federation/v2/state/{roomId}/{eventId}`, then `v1/state/…`, then the `v3/state/{roomId}?event_id=` form (`internal/service/fedgap.go:415`) — after a join that already carried the state (triaged 2026-11-20) |
| `TestThreadsEndpoint` | `/threads` answers the roots in the right order but bundles nothing: no `unsigned."m.relations"."m.thread".latest_event` (MSC3856). The comparison is on that pair, so ordering is not the problem (triaged 2026-11-20) |
| `TestThreadedReceipts` — `TestThreadReceiptsInSyncMSC4102` **passes** | no longer the push rule probe (closed 2026-11-20, see the queue): each now fails on its own subject, and **both subjects were answered on 2026-12-04** — an unthreaded and a threaded read receipt for one event are stored and sent side by side (`TestThreadedAndUnthreadedReceiptsCoexist`, `TestReceiptsOfTwoThreadsTravelApart`), and the unread counts are partitioned per conversation with `unread_thread_notifications` (`TestThreadUnreadCounts`, which walks the suite's own A–G timeline and every receipt it posts, checking `6/2 · 3/1 · 2/1 · 1/0` at each step). **The suite split the pair**: `TestThreadReceiptsInSyncMSC4102` passes (run 47337726714) and left the block list, while `TestThreadedReceipts` was run on purpose by that same job and came back red — the name therefore waits on the server, not on a skip list. What the local tests weigh (the counts against the numbers the case itself asserts) is now the smaller half of the evidence |

Server-server, the `tests` package (**13 red of 91** measured alone, 14 when it runs beside
the client-API suite — `docs/COMPLEMENT.md` has the two names that move with the load; this
package also holds `TestJumpToDateEndpoint`, which is why it never showed up in the 106):

| Test | Waiting on |
|---|---|
| `TestGetMissingEventsGapFilling`, `TestOutboundFederationEventSizeGetMissingEvents`, `TestOutboundFederationIgnoresMissingEventWithBadJSONForRoomVersion6` | the gap-filling answers a peer checks shape-for-shape |
| `TestInboundFederationRejectsEventsWithRejectedAuthEvents`, `TestCorruptedAuthChain`, `TestUnrejectRejectedEvents` | rejected-event bookkeeping: what we refuse because its auth chain is refused, and what we hand back about it |
| `TestFederationRedactSendsWithoutEvent` | redacting an event the peer has never seen |
| `TestFederationRoomsInvite` | the invite handshake as the suite drives it |
| `TestACLsForEDUs`, `TestRemotePresence` | server ACLs applied to EDUs; presence across servers (presence is stored per user, never streamed) |
| `TestIsDirectFlagFederation` | the `is_direct` flag surviving a cross-server invite |
| `TestJoinFederatedRoomFromApplicationServiceBridgeUser` | application services (queue B) |
| `TestJumpToDateEndpoint` | `timestamp_to_event` walking stream positions instead of the graph |
| `TestRestrictedRoomsRemoteJoinFailOverInMSC3787Room` | a restricted join redirected to another server, in a room of the MSC3787 version — the name measured green and red in two runs of the same commit an hour apart under the parallel preset (2026-11-20), so confirm it with `make complement-fed` alone |
| `TestNetworkPartitionOrdering` | **red once, cause not established.** Seen 2026-12-04 in the Complement job that briefly ran in CI: 76 green of 91 with the fourteen names above skipped, against 78 recorded on 2026-11-20. The case partitions two homeservers, so it is timing-sensitive by construction — and the federation answers changed the same day (`GET /event/{id}`, receipt EDUs on two edges). One run of one name is not a verdict in either direction: settle it with `make complement-fed COMPLEMENT_RUN=TestNetworkPartitionOrdering` on a machine with a container engine, alone |

The state-handshake change (step 27) is federation-only and did not move this tally: the package
measured 78 green with it in.

While the csapi names above stay red they set the price of a regression check, which is why
`make complement-fast` exists: the same 82 green without the 22 waiting names, in 159 s
instead of 409. It skips by `deploy/complement/blocked-csapi.txt`, a copy of the first table
that says so in its own header — when a row closes, that file has to lose the name too.
`make complement-both` runs this package and the client-API one at once, which is safe (one
Complement namespace per package) and costs 373 s for both where running them in turn costs
their sum.

## The queue — what is wanted, grouped

Order within a group is the order I would take them in; the groups are in rough order of what they
unlock. `- [x]` marks what this plan has already closed, with the step that did it.

### A. Things left half-open by the last steps (cheapest real wins)

- [ ] Decide what `/versions` may claim: the list stops at **v1.11** while the endpoint index this
      server is written against is **v1.19**. Naming a revision claims every stable addition it
      introduces, so raising it means going through v1.12 to v1.19 one revision at a time and
      marking the ones that are genuinely covered — a claim, not a number. Neither suite changes
      either way (this Complement gates nothing on `/versions`), which is exactly why nobody has
      been forced to check (2026-11-18).
- [x] The `/messages` chunk of a departed `joined` room — the check that was missing is the token rule above: from the token synced at the moment of leaving, a page of three is Bob's own leave and the two messages before it, and the same token walked forward is empty (`TestDepartedMemberReadsTheWindowTheyLeftIn`, 2026-12-04). The upstream name stays in `deploy/complement/blocked-csapi.txt` until a hand-run of the suite says so; nothing runs it automatically since CI stopped paying for it.
- [x] **An invitation that never arrived, and a join that answered 500.** Closed 2026-12-05 in v0.2.34:
      three faults found by inviting a real user on a real Synapse, described in FINDINGS.md. What they
      have in common is that every one of them was invisible from this repository's two suites, because
      both ends of `tests/federation` are the same forgiving server and Complement's invite tests speak
      between Synapse servers. Hence the new habit: assert the bytes a peer is handed.
- [ ] **A peer that refuses an invitation says so to nobody but the log.** `InviteRoom` writes the
      membership, pushes, and logs a refusal instead of failing the request — defensible, since the room
      has decided and a peer that is down should not undo that. But it is how this sat unnoticed for a
      day: Element reported the invite as done while Synapse refused every copy. Say which servers the
      invitation did not reach, in the response (`org.matrix.msc4357`-style extra fields or a plain
      `M_FORBIDDEN` when the peer refused on the event's own merits) so a client can tell the person the
      invite is local-only.
- [ ] **Audit the outbound federation surface the way the invite was found.** `transportPDU` is now
      confirmed to sit on every path that hands a stored event to a peer (`/send`, `/state`, `/event_auth`,
      invites, join state), and the endpoints that owe a chain carry one — but that was established by
      grepping call sites, not by measuring a strict peer. The invitations worth taking: a second Lattice
      and a Synapse in one lab, one room per join rule, and a check on both sides after every endpoint in
      `internal/api/federation.go` has been exercised. What it would catch is the class rather than a
      named bug: a field this server stores and must not send, a list a peer needs and this server thinks
      optional.
- [x] **`TestMessagesOverFederation`: a late joiner now asks for the history it missed.** Closed
      2026-12-05. The pagination walk has finished since 2026-11-18 and what it found was an empty
      past, because `GET /backfill` was an endpoint this server *answered* and never *asked*:
      `/send_join` hands over a room's state and not its past, so a member who joined after the
      events were written read their own join event above a silence. `internal/service/fedbackfill.go`
      is the asking — a backward page that ran out locally asks up to two servers that share the
      room, from the oldest event this server holds, and puts what it can judge into the room oldest
      first. It does not ask a room whose `m.room.create` this server holds (nobody has older), it
      believes a peer that named nothing older for an hour, and what arrives goes through the same
      receipt checks as an event that was pushed here. The name stays in the Complement red list
      until a hand-run says so, since CI does not run that suite.
- [x] **The table of graph leaves had drifted so far that every message this server sent forked the
      room again.** Closed 2026-11-29. `forward_extremities` is the set a new event cites in its
      `prev_events`, and it is only ever added to: a row is retired when a later event cites it
      *in that same write*, so every path that stores an event beside that write — the state a join
      handed over, an event named as somebody's authority, an outlier promoted into the timeline —
      leaves the row behind. Measured on a copy of the live database: **248 rows for four rooms,
      156 of them naming an event another event in this server's own store cites, 89 naming an
      outlier or a rejected event**; in `#iaa` the table held 245 rows and of the 20 a new event
      cited, **19 were superseded events and 1 a real leaf**. So every message `@operator` sent arrived
      at the other servers with 20 predecessors of which 19 were already in the room's past, and
      every server had to place it inside a fork — which is what the reporter saw as messages
      appearing in a random place in the channel, and what the log showed as 21 forward extremities,
      more than the 20 an event can cite. Three changes: `RepairGraphLeaves` rebuilds the table from
      the graph on start (measured on that copy: 248 rows to 5, 0 stale, 0 outliers), the promoted
      outlier branch of `storeIncomingPDU` advances the leaves like every other write, and leaves
      are read in this server's own counted order rather than by the `depth` a sender claimed.
      Covered by `TestGraphLeavesAreRebuiltFromTheGraph` and
      `TestGraphLeavesOfAHandwrittenLeafSurviveASecondStart`: without the repair that test builds a
      message on `["$outlier","$root"]`, with it on `["$second"]`. What this does *not* do: the room
      still has two real leaves, and closing a fork needs state resolution over the graph, which
      stays in the queue below.
- [x] **A timeline is ordered by when it arrived, not by where it sits in the graph.** Closed 2026-11-29: `events` carries `TopoPos`, this server's own count of where an event sits (`internal/service/topo.go`), counted on both append paths and counted once for the rows already on disk by `RepairTopoPositions`. `History`, `TimelineFor` and `TimelineUntil` now order by `topo_pos, stream_pos`, and where no predecessor is held the fallback is the claimed `depth`, exactly as sketched below. Two traps: GORM leaves a zero field out of the INSERT, so a `topo_pos` column without `default:0` arrives NULL on a row written before the repair, and NULL is not 0 to `topo_pos = 0` — measured on a copy of the live database, where the first version counted 0 of 569 events and the fixed one counts all 569. Measured
      2026-11-28 against the live server and the deployed tag v0.2.27, in `#iaa`
      (`!<room-id>:peer.example.org`), where `@operator:lab.example.org` had just rejoined.
      `EventRepoImpl.History` — which answers `/messages`, and `/relations` and `/threads` through
      it — filters, orders and paginates by `stream_pos`, the local arrival counter, and
      `EventRepoImpl.TimelineFor` picks a sync room's window from the highest `stream_pos` and
      returns it in arrival order. Arrival order is graph order only while events happen to arrive
      in graph order. In a federated room they do not, and after a join they certainly do not: a
      peer hands its batch over walking backwards from the forward extremity, so the batch arrives
      newest first. In that room 59 of the 73 events in the timeline have a lower `depth` than the
      event that arrived before them. Two visible failures follow: `?dir=b`, which must start at
      the newest and walk back, returned its first chunk starting at depth 381100
      (`$jmPUWWkwR74RfzdLFiPRHCIe9om0ONRFEQT7898iRZw`, 11-27 20:07:20) and walking *up* through
      `$8vMIxVv4jFbpWDiqKr0PSFwsl7348dhOP3rSP1moHys` and `$JvKbkaMd2V8ti_yuZqYYrQ3DSIfTztDZJjJNNG5K1c4`
      — oldest first; and the room's newest event, `$xy33eSvsN9jeJLbtAC99-3cC6c5TuERPpCmvH3wt4NI`
      (depth 381160, 11-28 14:46:22), was in no sync window at all, because the window was the
      twenty highest `stream_pos` values, depths 381100 to 381119, an afternoon that had already
      passed. A client that renders what sync gave and then paginates shows a room that looks empty
      or backwards while the newest message sits outside every window it can be handed. Shape of
      the fix: `/messages` and the first window of a room order by the graph, and an incremental
      sync may keep choosing *what* to send by stream position but sends it in graph order.
      Ordering keys on the graph are a position **this server computes**, not the `depth` a sender
      wrote: `depth` is the sending server's own claim, and a broken or willing peer can write any
      number in it (asaroton's tracker #99 was exactly that). The position is the one asaroton
      describes and the one Synapse keeps: walking known `prev_events`, take one past the highest
      predecessor, and fall back to the claimed `depth` only where the predecessors are unknown,
      with the stream position as tie-break. Measured on that room's 240 events, which is the
      shape of a real late join rather than a clean test: 68 of the 73 in its timeline have all
      their `prev_events` stored here, so 5 need the fallback - the walk alone is not enough - and
      the walk runs out clean (one step where the timestamp goes backwards, and no conflict with
      the claimed depths, so those senders told the truth here: the ordering was ours to lose, not
      theirs to fake). `internal/service/dag.go` already computes that position on the sending
      side (`depthAfter`), so the receiving side is the missing half. Pagination tokens carry the
      ordering key, so they need a second token kind, and sliding sync's `prev_batch` and stored
      `TimelinePos` read the same rows. The `timestamp_to_event` line below is the same mistake one
      endpoint further.
- [x] **One redaction of an absent event made every sliding sync of a user a 500.** Same room as
      the two lines above, measured 2026-11-28 from a copy of the live database: it holds three
      `m.room.redaction` events whose `redacts` targets are absent from `events`, and
      `slidingRedactions` wrapped that storage miss in `matrix.ErrInternal` — so
      `POST /_matrix/client/v4/sync` answered `500 M_UNKNOWN: internal server error` for
      `@operator:lab.example.org`, on every request, because one room in his list holds a redaction
      of an event this server was never given. Absence is now read as absence: the target is
      skipped, exactly as the `target == nil` guard beside it already meant. Covered by
      `TestSlidingSyncSurvivesARedactionOfAnEventItDoesNotHold`, which seeds the row through
      `EventRepo.Create` and asks both spellings of the endpoint — both answered 500 before the
      fix. Grep the class:
      `matrix.ErrInternal(err)` around a `Get`/`GetInRoom`/`Content` call is a missing row turned
      into a fault; `persist.IsNotFound` is the mapping (FINDINGS.md).
- [x] **A departed member comes back when state arrives out of order, and then their server keeps
      receiving the room.** Closed 2026-11-29 with the position above: `stateTakes` compares the arriving
      event's graph position with the position of what the room holds for that key, an older arrival
      leaves the state alone and says so in the log, and a side effect runs only for a membership that
      took. The four members named below are still held wrong on the live database: the repair counts
      positions, it does not re-decide state already settled, and re-deciding it is state resolution.
 `room_memberships` is written in arrival order, so of two member events
      for one user the one that arrives last wins, not the one that is newer in the graph. Measured
      in that same room: `@xiro:rixo.nl` (leave at 03-02, join at 03-01) is held as `join`;
      `@sander:tessera.oele.net` (leave 11-06, and a leave and a join both stamped 10-29 13:57) is
      held as `join`; `@leto:bedrageri.dk` (leave 02-23, join 02-21) is held as `join`; so is
      `@operator:home.operator.nl` (leave 07-31, join 07-28). Those rows feed
      `destinationsOfRoom`, which is right to ask the table who is in the room — so the server sends
      that room's events and EDUs to four homeservers that have no member in it, which is noise in
      the outbox (hours of retries to `rixo.nl`, whose name has no address at all, visible in the
      log as `(0 PDU(s), 3 EDU(s))`) and a disclosure: a room's traffic to a server nobody in that
      room uses. The rule the specification gives is the narrow one — a server belongs to a room
      while it has at least one member with `join`. Shape of the fix: what the state is after an event
      comes out of state resolution over the graph, not out of which write arrived last - the same
      topological position the item above needs, and the reason asaroton gives for the same rule.
- [x] **Nothing says a room arrived.** Closed 2026-11-29: `HandleSendTransaction` prints one line per accepted transaction naming the peer, the number of events, the rooms and how many each carried — receipts and device lists folded into that line rather than logged per minute. An accepted inbound `/send` transaction is applied without a
      log line, and Caddy in front of this deployment writes no access log at all, so an operator
      watching a room that shows nothing can prove neither that a peer delivered it nor that nobody
      did. That cost three rounds of this investigation: the room's operator could see only their
      own failures, this server could see only its own, and the messages that had in fact arrived
      turned the diagnosis around twice. At least one line per accepted transaction, naming the room
      and how many PDUs it carried, at `info` with the sender at `debug`.
- [x] **`Lattice never asks another server for events by ID.`** Closed 2026-12-04 — and the
      measurement this line was written from did not reproduce, so it is corrected here rather
      than quietly closed. **Both directions already worked.** Serving: the route has been
      registered since `03e50ea` and answers `origin`/`pdus` through
      `internal/service/fedread.go`; asking: `Service.fetchEventFromPeer` has existed since
      `d0a2d8d` and is the read that closes an incomplete auth chain
      (`internal/service/fedapply.go:220`), a state chain named by `state_ids`
      (`internal/service/fedgap.go:446`) and a graph whose parents were named but never given
      (`internal/service/fedgap.go:482`, `closeNamedHoles`) — and
      `TestAServerAsksForTheHistoryItWasNeverSent` proves that last one lands events this
      server was never pushed. On the live server the path answers `401 M_UNAUTHORIZED "the
      authorization scheme is \"\", not X-Matrix"` to an unsigned `GET` today, which is what
      only a *registered* federated route can say. The two symptoms the line describes are two
      readings of `handleUnknownEndpoint`: a known path asked the wrong method gets `405
      M_UNRECOGNIZED` naming the methods it accepts, and with `-federation` off every
      federation path answers the configuration message — neither is a stub, and there is no
      `PUT` handler on the path at all.

      What the endpoint actually owed was a field and a test. The specification names three
      **Required** fields on this answer and Lattice served two: `origin_server_ts` was never
      in it, so the strictest reader of the response had an answer it could not parse — the
      `device_display_name` class of 2026-11-24, on the server-server side, where the cost of
      an unparseable answer is a refused event blamed on its sender. Added (`fedread.go`), and
      `TestAPeerReadsOneEventByID` pins the rest: the answering server's name, a moment on the
      answer, exactly one PDU, that PDU *hashing to* the id asked for (room version 11 leaves
      `event_id` out of the event, so a peer checks the derivation and not a field — the first
      version of this test asserted a field that must not be there and failed on the real
      shape, which is the measurement worth keeping), the peer's own shape check and content
      hash over the served form, the content reaching a server that is in the room, and `404
      M_NOT_FOUND` for an id this server does not hold. `GET /event/{eventId}` is now also in
      `TestTheGraphOfARoomIsNotPublishedToStrangers`: a stranger holding a guessed id was the
      one read of a room's history that had never been refused in a test.

      What this does **not** close is the thing the line was reaching for: reading a late
      joiner's history into the room it joined after (`TestMessagesOverFederation`, its own
      line above). The read by id exists; nothing asks a peer for *the room's past* — that is
      backfill, one floor down in queue C.
- [x] `/messages` says when the walk is over: `end` is omitted once there is nothing further — at
      the beginning of the room and at a `to` bound — instead of repeating `from` for as long as the
      client is willing to ask. A conforming client stops on the absence, so an always-present `end`
      was a loop, and an expensive one: it pinned the suite for 40 minutes (2026-11-18).
- [x] The federation state handshake in both directions: this server now serves the v3 query form (`GET /_matrix/federation/v3/state/{roomId}?event_id=`) as well as the v1/v2 path forms, and asks peers v2 → v1 → v3 before falling back to `state_ids` plus a fetch per event. Asking only the query form was answered with nothing by a server that has the state and not that route (step 11's machinery, closed 2026-11-04).
- [ ] `TestJumpToDateEndpoint`: `timestamp_to_event` should walk the graph, not stream positions (step 26).
- [x] A power level of **0** that a room wrote for one event type is honoured: `power.EventRequired` now answers whether the `events` map named the type, and `requireLevel` falls back to the default only when it did not. Reading a written 0 as "nothing was said" answered an ordinary member with `need 50` for a type the room had lowered to anybody (`TestAnEventTypeNamedAtZeroIsOpenToAnyMember`, `TestEventRequired`, closed 2026-12-04). A deliberate `state_default: 0` is still not distinguishable from an absent one — `power.ApplyDefaults` says so in its own comment.
- [x] `/messages?to=` is honoured: `to` is inclusive in both directions, so a window asked by its two ends returns that window and not the rest of the room (closed 2026-11-04; `TestRoomMessagesLazyLoading`, which passes `to=`, is green again). Amended 2026-12-04: this line claimed `from` was exclusive too, and that half was the bug below.
- [x] Token inclusivity around `from` settled 2026-12-04, and it was a rule rather than a pass: **a token names an event; a backward walk starts at it, a forward walk starts past it**. A `/sync` `next_batch` sits on the newest event the client holds, so a backward page that skipped that event answered "anything but here" (`TestBackwardPageStartsAtTheEventItsTokenNames`). The other half was in what the server minted for itself: a forward `end` written as *position + 1* is a cut, and where a room's next event occupies that very position the next page walked past it — a six-message room covered four of six in `TestForwardPagesLeaveNoHole`. Backward pages now name the event just beyond the page (the row the walk touched to learn it was full), forward pages their own last event, and `/context`'s cursors follow the same rule (`TestContextHoldsTheNextEvent`).
- [ ] MSC2675 is not applied to `/threads`, `/members?at=` or `/state/{eventId}` (step 23).
- [ ] `m.ignored_user_list` filters sync timelines and invites only; `/messages`, `/search` and `/relations` still carry an ignored user's words (step 25). Written down as a skipped test on 2026-12-04 — `tests/compat/ignored_reads_test.go`, with the file-by-file inventory in the handover section at the top of this file. It also found the rule in `/sync` to be stricter than the specification: state events of an ignored user must still be sent.
- [ ] Lazy loading is recomputed per response instead of remembered per device (step 25).
- [ ] As-of state reads cost one lookup per key; the complete answer is resolution over the event's ancestry, or per-event snapshots (step 26).
- [x] `TestSync`'s "times out inside a full parallel run while passing on its own" — run alone on 2026-11-20 it fails in 22 s on `presence.events is empty`, and the full package run the same day fails it too. Nothing to do with the long-poll wake-up: it is the presence decision, and it is shared with `TestMembersLocal` and `TestPresenceSyncDifferentRooms`.
- [x] An unknown push rule **kind** answered `400 M_INVALID_PARAM` where an unknown rule answers `404 M_NOT_FOUND` (closed the same day it was measured, 2026-11-20). A kind is a namespace: asking for a rule in a namespace this server does not have is the same question as asking for a rule that is absent, and a client probing "does this rule exist?" can only tolerate the second answer. Reading it also exposed two neighbours: the three mutations of a rule (`DELETE`, `…/enabled`, `…/actions`) answered **`200 {}` for a rule that is not there at all** — a gorm update matching no row reports nothing — and creating a rule *inside* an unknown kind is a bad request rather than a missing resource, so that one keeps `400`. `tests/compat/push_test.go: TestPushRuleNotFoundSaysSo`.
- [x] **`/keys/upload` validated nothing about the device key object.** Closed 2026-12-04. A
      `device_keys` with no `algorithms`, no `keys` and no `signatures`, and one whose `user_id`
      names another account, were both stored with 200 (measured 2026-11-20). Two things were
      wrong with that, and only the first is the one the suite reported: a document missing the
      Required fields is not a device key, and the strict readers of `/keys/query` — ruma above
      all, which is the reader this server has been taught by twice now — refuse the answer they
      find it in, so one half-written device costs the client every other device of that person.
      The second is quieter and worse: an object naming somebody else's account was published
      under that account, so any device could hand out a device of a person who never uploaded
      it. `checkDeviceKey` (`internal/service/keys.go`) now asks the object for the five Required
      fields, for `ed25519:<device_id>` among its `keys` and for a signature under the account's
      own name made by that same key id — "The JSON object must include the public part of the
      device's Ed25519 key, and must be signed by that key" — and refuses a `user_id` or
      `device_id` that names something other than the access token's, with `M_INVALID_PARAM`
      because the token decides that and not the shape. A refused upload stores nothing, costs
      the device nothing, and an upload carrying only one-time keys — the top-up a client repeats
      on every sync — is untouched, because `device_keys` "may be absent". Tests:
      `TestADeviceKeyUploadIsRefusedWithoutWhatTheSpecificationRequires`, eight refusals each
      naming one field, plus the still-working conforming upload after them. Three existing
      compatibility tests were uploading objects of the old, accepted shape (`signing.ed25519:…`
      and an empty `signatures`) and now sign properly; the placeholder helper in
      `tests/compat/keys_test.go` says in its own comment that the server does not check the
      bytes.

      **What this deliberately does not claim:** the signature is still not *verified*. The shape
      and the identity are checked; whether those bytes are what that key signed is not, and a
      key that fails that check would be served to peers today exactly as it was yesterday.
      Verifying it means refusing on upload and re-checking what is already stored, and that
      belongs with `/keys/claim` and the cross-signing checks rather than smuggled in under this
      fix. It is the next line in queue A.
- [ ] `/keys/upload` checks the shape of a device key now, and still not its **signature**. The
      bytes the Ed25519 key covers are what makes that document belong to the device that
      published it, and a key whose signature does not verify is served to peers and to every
      device that queries it — as it has been since the first release. Building it means
      refusing on upload, re-checking the rows already stored (or naming what a repair would
      do to them), and reading the same rule in `/keys/signatures/upload`, which verifies
      cross-signing signatures today. Do it with `TestADeviceKeyUploadIsRefusedWithoutWhatTheSpecificationRequires`
      beside it, whose helper says in plain words that the signatures it sends are placeholders.
- [ ] `/threads` carries no MSC3856 bundle: the roots come back in the right order without `unsigned."m.relations"."m.thread".latest_event` (and so without the per-thread `count` that comes with it).
- [x] **A threaded read receipt no longer erases the unthreaded one.** Closed 2026-12-04. A
      receipt was stored per (user, room, receipt type), so posting an `m.read` for a thread
      updated the row that spoke for the room, and `/sync` reported one where the specification
      keeps both. "Each `user_id`, `receipt_type`, and categorisation (unthreaded, or `thread_id`)
      tuple must be associated with only a single `event_id`", which is four parts and not three:
      `persist.Receipt.ThreadID` joins the unique scope, with `RepairReceiptScope` rebuilding the
      index on a database that predates the column (AutoMigrate never rewrites an index that
      exists) and normalising the NULLs that a column added over old rows leaves behind — NULL is
      distinct from every other NULL to SQLite, so an index over it would happily hold any number
      of unthreaded receipts while the query for "the unthreaded receipt" found none of them
      (`TestReceiptScopeOfAnOldDatabaseRepairs` writes such a database and opens it).

      Storage was only half of it. The content of an `m.receipt` addresses a receipt as event then
      type then user, so there is exactly **one slot** per (event, type, user) and two scopes want
      it; writing the second deletes the first. The specification settles this where it can —
      "receipts SHOULD be batched into one event per room **and thread**" — and a sync now emits
      one ephemeral `m.receipt` per scope, unthreaded first, with `thread_id` inside the receipt
      object as the Receipt table says. That also settles the federation side: the outbox keys an
      entry by its edge, so the two receipts travel on two edges instead of overwriting each other
      before delivery (`TestReceiptsOfTwoThreadsTravelApart`, which reads them back on the peer and
      out of a client's sync there). MSC4102, the proposal the blocked case is named after, exists
      only because the shape cannot say both inside one object; splitting by thread means this
      server never has to choose.

      Two places have one field per room and cannot split, and both take MSC4102's stated
      precedence — the unthreaded claim wins: `GET /rooms/{roomId}/receipts` (which now also puts
      `thread_id` in the receipt object, so a thread-only receipt can be recognised) and the
      receipts section of a sliding sync, which used to read `list[0]` and would otherwise have
      dropped every thread. Both are written beside the code with the rule they follow.

      The body's `thread_id` is checked rather than swallowed, mirroring what the specification
      asks the endpoint to reject with `M_INVALID_PARAM`: not a string or empty, a thread on an
      `m.fully_read` marker, and an event that is neither the thread root nor in that thread —
      a receipt is an "up to" marker, so filing one under the wrong thread quietly closes a
      conversation nobody read. `"main"` names the main timeline, which is a *threaded* receipt
      that leaves the room's own receipt where it was. The wider net the specification sketches —
      an event recursively related to a thread member — is written as the limit of what this server
      accepts instead of being quietly missing.
- [x] **MSC3771 thread unread counts.** Closed 2026-12-04. `/sync` answers
      `unread_thread_notifications` — a map from thread root id to the same two counts, a thread
      without notifications omitted, the whole block omitted when no thread has any — and the room's
      own `unread_notifications` narrows to the main timeline when the filter asks
      (`room.timeline.unread_thread_notifications`, plus the unstable spellings clients that were
      written before it settled send). Without the flag the two conversations are summed, which is
      what a client that knows nothing of threads reads as "messages waiting for you".

      The counting is per conversation against a read-up-to position per conversation: a thread is
      read up to where its own receipts say **and** where the receipt that speaks for the room says,
      whichever is further (`readAnchors`). An event belongs to a thread when it carries the
      `m.thread` relation — the shallow answer the specification asks for ("it is not recommended
      that the server tracks the full relationship graph"), and the same shallowness the receipt
      check above kept.

      Two bugs that were already in the room's counts fell out of the way while measuring this, and
      both were fixed rather than worked around; see the day's findings:
      **the counts were measured from the sync cursor**, so a message the user never opened left the
      badge as soon as another device synced past it; and **the "receipt never moves backwards"
      guard compared the position of the receipt row (when it was posted) with the position of an
      event**, which is true for every receipt a client posts after the fact — marking an old
      message read did nothing at all, in any scope. A third finding is a distinction rather than a
      bug: the push gateway's `counts.unread` is "the number of unacknowledged notifications" and
      counts a room's invitation, while `/sync`'s unread counts are the messages waiting inside the
      room and start at the join — two badges, two questions, now two functions
      (`unacknowledgedCounts` beside `unreadCounts`).

### B. Structural gaps — what other software needs in order to attach

- [ ] **Application services** — registrations and namespaces, `as_token` auth with `user_id`/`device_id`, transaction delivery with ephemeral data, user/alias queries. Nothing bridging works without it, and it is how a bot holds an identity here.
- [x] **Push delivery** — `POST /_matrix/push/v1/notify` as a *client* of a push gateway, with `event_id_only` and rejected pushkeys (built 2026-11-27 for v0.2.23; reported the same day by the lab as `a_pusher_has_the_homeserver_knock_at_the_gateway`, "the homeserver never knocked at the gateway for the message", and `a_browser_s_pusher_carries_its_subscription_and_the_names`).
      It had been true since the first pusher: the endpoint accepted the registration,
      `GET /pushers` listed it back with `active: true` and the right `data.url`, the rules decided
      that a message in a room of two was worth a notification, a notification row was written for
      `/notifications` — and no request was ever made to the URL the client supplied. Reported from
      the lab's own gateway, which counted 0 requests in 30 s. What the specification says is
      "the homeserver starts sending HTTP requests to the Push Gateway using the supplied URL", and
      "this may result in making a request to the configured push gateway".
      `internal/service/pushdeliver.go` is that loop: the request is rendered while the event is
      still being sent and put on a queue of 256, and a worker makes the call — so a gateway that
      is slow or dead cannot hold up a message that is already accepted, which is the same reason
      the federation outbox exists. One request per recipient per gateway and format, because
      `counts`, `unread` and `prio` describe the recipient and not the device, and devices that
      share both ride along in `devices[]`. `event_id_only` stops at `event_id`, `room_id`,
      `counts`, `prio` and `devices` — no `content`, no `sender`, which is what the lab's gateway
      asserts; a full pusher gets `sender`, `type` and `content`, with the pusher's
      `default_payload` underneath it. `data` travels whole, so the `account` label a client put in
      its own pusher data comes back in the payload. `prio` is high when the matched rule sets a
      sound. A gateway's answer is acted on: a `rejected` list or a 400 makes the pushers go, a 404
      is a wrong URL and says nothing about the pushkey, 429/408/5xx and unreachable are retried
      three times with doubling backoff and jitter, and giving up says so in the log — silence is
      what made "we never called it" indistinguishable from "nobody wanted us to".
      Seven tests in `tests/compat/pushdelivery_test.go`: the knock itself with every field the
      lab's gateway checks, the sender excluded from their own message, the full format carrying
      the event, both gateway answers that mean forget this device, the retry after a 503, rules
      still deciding (a switched-off recipient gets nothing), and an email pusher never becoming a
      gateway request. End to end on the lab's exact steps, including the listener on 127.0.0.2:
      `.agent-work/v111/push-e2e.py`.
      What it does not do yet: a membership event is still not judged, so an invite reaches no
      gateway — see the item below, which is now unblocked rather than blocked on a gateway to test
      against. And the URL is user input this server dials without asking anybody: see the outbound
      address policy above.
- [ ] **An admin surface** — user list/get/create/update/deactivate/reset, room list/details/delete, force-join, purge. Today: four routes and the CLI.
- [ ] **Authentication that is not a password** — `/login/sso/redirect`, `m.login.token` from an identity provider, MSC2965 discovery, `POST /v1/login/get_token`.

### C. Federation and interop

- [x] **Audit the federation responses for the re-marshal bug class (T-4014).** Answered 2026-11-22, and
      it found something — in the **store** path, not the response path: an inbound PDU is stored with
      `matrix.Encode` (plain `json.Marshal`, which escapes `&`, `<` and `>`), so the bytes served later are
      not the bytes the origin signed. The response side is safe by construction. Fix and test in queue H.
- [ ] Wire `OutboxRepo.Prune` to maintenance. The queue keeps what a peer never received, which is
      right for an hour and permanent for a month: a room holding members of servers that disappeared
      re-queues device list updates for them forever, and each of those is an attempt some live peer
      waits behind. The repo method exists and takes an age; nothing calls it.
- [x] **The queue's backoff never engaged, and that starved the peers that answer.** The jitter was
      drawn in nanoseconds and subtracted as milliseconds, putting the next attempt up to four and a
      half years in the past: five gone-away servers were due on every flush, held the oldest work, and so
      took every destination slot a message to a live server could have used. The delay is now one
      exported, tested function (`service.OutboxRetryDelay`), the pass bound covers both of
      `DueDestinations`' sources instead of one, and queued events go before ephemeral messages
      (2026-11-18, found from `retried in -15278539382ms` in a live log).
- [ ] A join has no budget of its own. A key document is fetched under ten seconds and a server that
      answered nothing is asked again only after a hold-back, but the first pass over a room whose
      state names five gone-away servers still waits for each of them one after another. The complete
      answer is one deadline for the whole verification, shared by every key it needs — what a client
      deserves is "this room cannot be verified, here is which server", not a longer wait.
- [ ] Do not ask a peer for state a join already handed over. After a `make_join`/`send_join` that carried
      the state, the v2 → v1 → v3 chain at `internal/service/fedgap.go:415` still walks the state endpoints
      — three round trips per join on a live peer, and Complement's mock counts each of them as a protocol
      error, which is the only reason `TestSyncTimelineGap` is red now that its assertions pass
      (triaged 2026-11-20).
- [ ] An outbound **address policy**: what a name may resolve to before this server dials it.
      Two places dial today and neither asks anybody first: the push gateway URL of a pusher
      (`internal/service/pushdeliver.go`, 2026-11-27) is user input that is posted to as soon as a
      message arrives, so an account can aim this server at a link-local metadata endpoint or a
      port on its own network; and
      `internal/federation/transport.go:208` is a bare `transport := &http.Transport{}` — default
      resolver, default dialer, nothing refusing loopback, link-local or RFC1918, and nothing pinning
      the address between looking a name up and connecting to it, which is the half that matters: a
      name answering differently the second time is the classic way past a check made the first. A
      peer's `.well-known`, a key perspective's answer and every federation destination go through it.
      Found auditing the abandoned `retry` branch's open tasks against this tree
      (`.agent-work/retired-retry-line-20261109/TASK-AUDIT-20261120.md`, 2026-11-20) — the one gap in
      there this line neither has nor had written down. It belongs with the first fetch of a URL this
      server did not choose, and that is URL previews: `internal/api/media.go:188-192` refuses them
      today with "URL previews need an outbound fetcher, which Lattice does not have", so the policy
      and that endpoint should arrive together (queue D).
- [ ] Verify the key server's own signature over a `keys/query` answer. What is checked today is that
      each document names the server asked about and is signed by the keys it publishes; the signature
      over the aggregate response is what tells this server that the answer came from the key server
      it named rather than from something between them (TLS covers the wire today, so this is closing
      the trust boundary rather than opening a hole).
- [ ] Answering a key query about *this* server's own name should read the local keyring. Asked by a
      peer acting as a notary, the lookup goes out over the federation port and lands on this server's
      own listener — which needs `-key-perspectives` to name a server that is not this one, and costs
      a round trip through the network for an answer held in the database.
- [ ] Rejected-event bookkeeping (`/missing_events` and the rejected-event routes) — four Complement cases.
- [ ] Federation `POST /v1/publicRooms` at v1 (both public-room routes were registered at `/v3`).
- [ ] Verify the authorising server's signature on a restricted join, rather than trusting the claim.
- [ ] Refresh the server-server red list and re-rank what the 30 remaining cases are waiting on.
- [x] `PUT /v1|v2/invite/{roomId}/{eventId}` — served, with invite rejection and rescinding (verified 2026-11-04; the gap lists that claimed otherwise were stale).
- [x] Gap filling both ways, and closing a hole a chunked answer left by fetching the missing parents by id (steps 11, 24).
- [x] **Keys of servers that can no longer publish them** — `-key-perspectives` (default `matrix.org`) asks a key server after the peer's own answer failed, holds its answer to the same discipline (names the asked server, signed by the keys it publishes), and believes an expired document only for events written before its own expiry. A key fetch now has its own ten-second budget, one flight per server, and a remembered hold-back after a failure: what a dead name costs is one short wait, not a timeout per event (2026-11-18, and the reason a room holding `rixo.nl` or `tessera.oele.net` events could not be joined at all).
- [x] Knocking, restricted rooms and the space summary that authorises them, both directions (steps 17-19).

### D. Client surface a user feels

- [x] **A `summary` on joined rooms in `/sync`.** Closed 2026-12-04, and the fix was a parent,
      not a feature: `m.heroes`, `m.joined_member_count` and `m.invited_member_count` were all
      computed and sent — loose on the joined room, under a comment that said the summary of
      v1.3 "lives directly on the joined room". The specification puts them in a nested
      `RoomSummary` under the field `summary`, and a client looks for the field, so a server that
      answered every part of the question was read as one that answered nothing.
      `internal/matrix/sync.go` now has `RoomSummary` under `JoinedRoom.Summary`; the values come
      from the same `syncRoomSummary` as before, and all three go out every time rather than only
      when they changed (the specification permits omitting an unchanged field, and a client that
      has to remember what it saw last in order to notice an absence is caching work this server
      does not need it to do).

      With it came the rule written beside that block, which this server broke in the other
      direction: **"When lazy-loading room members is enabled, the membership events for the
      heroes MUST be included in the `state`, unless they are redundant."** Lazy loading filters
      the member list to the senders of the window plus the reader, so a summary naming five
      people could arrive with none of their memberships in the state — a room list unable to
      render a single name, which is the round trip the rule exists to prevent. Heroes are now
      added to the members a lazy state block keeps, and the window still wins: a membership the
      timeline carries is the redundancy the rule excuses. `TestLazyLoadedSync` had *pinned the
      violation* — it named carol, who joined last and is a hero, as somebody with no business
      being in the state block. It is amended rather than relaxed, with the sentence it was
      amended for written above it so nobody "fixes" it back; and
      `TestLazyLoadedSyncCarriesTheHeroesOfItsSummary` weighs the promise on its own, on a room
      big enough to show the cap of five and to keep a silent non-hero out. `TestSyncRoomSummary`
      reads the wire as well as the typed response — a field that goes out under the wrong parent
      is invisible to the typed read — verified by emitting the old shape again: heroes came back
      empty, `summary.m.joined_member_count` came back nil, and the loose-field check fired.

      What the queue line also carried — the global `account_data` section — has been answered
      since 2026-11-24 (`m.push_rules`); what that case hid is still the upgrade transfer in
      queue F.
- [x] **The `/keys/query` answer for a user with no devices: decided — present, as an empty
      object.** Closed 2026-12-04. The suite wants the user present as an empty object; v1.19's
      wording ("the corresponding user or device is missing from the `device_keys` result") reads
      as a defence of omitting them, and the two are not in fact in conflict: that sentence is
      about a user or device that is **unknown** — *"If the homeserver could be reached, but the
      user or device was unknown, no failure is recorded"*. A person holding an account here is
      not unknown to us; they are deviceless, which is a different fact and gets a different
      answer. `localKeyQuery` now answers a local account that exists with `"@user:here": {}`
      and keeps an account that does not exist absent, so the three states a client can meet stay
      distinguishable: an object with devices, an empty object (nobody has published a key), and
      no entry at all or a `failures` line (this server cannot answer for that name). The client
      deciding whether it can write to a room needs exactly that difference — an empty object is
      "this member has never opened an encrypted room", a missing entry is "I could not ask".
      Synapse answers the empty-object way, which the suite's own case assumes. Test:
      `TestKeyQueryAnswersAPersonWithNoDevices`, which asks about a user with a device, a user
      without one, and a name that is no account, in one query.
- [ ] `state_after` on `/sync`; the top-level `presence` and `org.matrix.msc3814.e2ee` sections filled or removed.
- [ ] `DELETE` on account data (MSC3391), `m.fully_marked` where it is still missing, `/relations` recursion.
- [ ] A real search index (full text) instead of substring matching: stemming („kilns” for „kiln”) and a rank that is not a word count. The words of a term are already AND-ed, `Complement/TestSearch` is green, and paging, context and field keys work.
- [ ] `POST /_matrix/media/v1/report`, and URL previews — and previews come second to the outbound
      address policy in queue C, because a preview is this server fetching a URL a client typed.
- [ ] Decide what an upgraded room may do afterwards. Nothing on the path that accepts an event reads a
      tombstone: `Predecessor` appears in this tree only where a room is created
      (`internal/service/directory.go:397`), so a room whose own state says "use the other room" keeps
      accepting events. Refusing them changes behaviour for clients that have not seen the tombstone, so
      it is a decision first and a patch second — and the federated half rides with it: a tombstone
      arriving over federation, and whether a user's push rules move to the new room with them. From the
      `retry` branch's open list, audited 2026-11-20.
- [x] Lazy loading that is lazy on `/sync` and `/messages`, MSC3023's ignore list applied server-side, `/members?at=`, departed rooms read as of the leave, sync filters honoured, the `leave` section rebuilt, MSC2675 per-event visibility (steps 23-25).

### E. The MSC surface (where client features arrive first)

- [x] Delayed events (MSC4140), sinds 2026-12-05: de unstable-routes, `org.matrix.msc4140.delay` op
      `/send` en `/state`, `syd_`-handvatten met restart/cancel/send-now, en een loop op
      `-delayed-events-period`. Zie FINDINGS bij `MSC4140` voor de vorm en de reden van elk detail.
- [ ] Thread subscriptions (MSC4306/4308) — the `postcontent` push rule kind is
      still wanted (it is what those rules live under), but it is no longer what stops
      `TestThreadedReceipts` and `TestThreadReceiptsInSyncMSC4102`: since 2026-11-20 their setup
      probe is satisfied and they fail further along, on thread unread counts in `/sync` — see
      `TestThreadsEndpoint`'s row above. Invite filtering (MSC4155), relation filters in
      `/messages` (MSC3874), poll push rules (MSC3930).
- [x] A sliding sync connection that never slept again after a restart, and the position token
      that could not be shown twice (measured 2026-11-27 by the lab on v0.2.22 through v0.2.24;
      fixed for v0.2.25, in the subject the operator chose).
      Two reports, one machine behind both. **The restart that forgot it had spoken:** after a
      client started a connection over, every following request answered in 0.01 s with every room
      marked `initial` again and the same `pos`, forever — fifteen requests a second per device and
      no long poll at all. The cause was not in the sliding sync code: both sliding tables embed
      `gorm.Model`, so a delete is a *soft* delete, and `ResetRooms` left every room row occupying
      its unique `(conn_key, room_id)` index while every read filtered it out. The next write hit
      its own `ON CONFLICT` clause and quietly updated a row nobody would ever read again, so the
      connection never learned that it had shown a room — and a connection that always has
      something to say never waits. Same for `TrimRooms` and `Forget`. Fixed with `Unscoped()` on
      all three, the way `PushRuleRepo.Delete` has done since the same trap was found in push rules.
      **And the position that could not be shown twice:** MSC4186 says a client may cancel an
      in-flight request and send another with the same `pos`, and that a server MUST keep its
      per-connection state correct when several requests carry the latest token. This server
      required the token to equal the position it had *last answered with*, so a client that
      cancelled a request it had been answered for — which is what opening a room does — was told
      `M_UNKNOWN_POS` and had to restart, which put it straight back into the bug above. The lab
      counted eight of them and every one followed that pattern. A connection now remembers both
      the position it is at and the highest position the client has asked about (`ack_pos`) and
      honours either: one step back is a client retrying, one step further is a client that lost
      the thread and is still answered with `M_UNKNOWN_POS`.
      Measured rather than believed, before and after, against a real binary on the lab's own steps:
      eight continuations after a restart answered in 0.01 s each and re-sent every room; after the
      fix the same eight each waited the full timeout and sent nothing, and a message that arrived
      while one of them waited was answered promptly, with a position that moved and the room not
      marked initial again (`.agent-work/v111/sliding-e2e.py`). Measured the way the lab measured
      it too: one quiet minute with a list connection and an extension-only connection, both
      long-polling at 30 s, gives **2 requests per minute per connection** — the floor the timeout
      sets, 60/30 — with no early answer and no room sent twice, against their 2845 per minute for
      the room list and 4383 in the browser on v0.2.23 (`.agent-work/v111/sliding-quiet-minute.py`).
      The extension loop sitting at the same floor matters: `to_device`, `e2ee`, typing and receipts
      do not answer of their own.
      Three compat tests, one of which is
      an older test of this repository's own that asserted the refused-retry behaviour MSC4186
      forbids — amended, with the sentence it was amended for written above it, so that it is not
      "fixed" back.
      The sweep this prompted: 37 models combine soft delete with a unique index. Beyond the two
      sliding tables, no repository deletes one of them without `Unscoped()` — read site by site,
      the single other hit being a Go method named `Delete`, not a GORM one.
- [x] A sliding sync answer the client never read no longer counts as delivered (measured
      2026-11-27 by the lab on v0.2.25 and v0.2.26 in `pausing_in_the_middle_of_syncing_loses_nothing`,
      and replayed here against both binaries: **4 of 6 attempts lost the message**, identical on
      both releases — v0.2.26 only moved the timing of the lab's pause. Fixed for v0.2.27, on the
      go the operator gave for this subject.
      `.agent-work/v111/sliding-abort-probe.py` is the repro: a room filled past the subscription's
      `timeline_limit` of 20, a long-poll on position P, one message, the socket closed unread
      after 0 to 500 ms, then the same request again with P. At 0 and 100 ms the long-poll was not
      answered yet and the retry delivers; at 200 ms and beyond the retry answers `{"pos":"P+1"}`
      with no room, no timeline and no `limited`, and the event never returns — while a fresh
      `conn_id` on the same device and room lists it immediately, and `/messages` from the
      `prev_batch` the lab tried also has it. So the room is fine and this connection's window
      simply stepped over it, with no flag saying so.
      The mechanism is two lines apart, both in `internal/service/sliding.go`. `fromPos` for a
      request is `conn.row.LastPos` rather than the position the request carries, and
      `commitSliding` advances `LastPos` and each room's `TimelinePos` while the response is being
      built — before anything has been written, let alone read. The lab saw exactly that in their
      proxy log: the server had sent nothing back yet at the moment the client closed. A position
      the client has never been given is then behind the connection's own line, and MSC4186 says
      it must not be: "The server cannot assume that a client has received a response until it
      receives a new request with the `pos` token set to the `pos` it returned in the response."
      What was built: the rows still record what the server last answered, and the connection
      forgets the part of that the client has not vouched for. `clampSlidingKnown` folds every
      room's `TimelinePos` and `TimelineCount` back to the highest position the request carried —
      the client's own statement of what it holds, already kept as `ack_pos` for the refusal check
      — and names the rooms it folded, which the room builder then sends as `initial` again: a
      room whose only delivery was an unacknowledged answer has not been sent to this connection.
      `BumpStamp` is left alone, because it is a timestamp and folding it would invent activity.
      The stored rows are not rewritten, so a connection that goes on to acknowledge simply finds
      its markers already right. Two consequences, both intended and both in the new test: a client
      that re-sends the latest position for its own reasons gets that window a second time, which
      MSC4186 allows and clients deduplicate by event id; and `initial` now follows
      "acknowledged on this connection" rather than "ever sent".
      Measured after: the same probe, six attempts with the socket closed at 0 to 500 ms — **0
      lost**, the room returning `initial: true` with `limited: true`. The v0.2.25 probe still
      passes (`restart` and the cancel-and-resend checks), and a quiet minute is still two requests
      per connection per minute, so nothing about the sleep was traded away. New compat test
      `TestSlidingSyncRedeliversAnAnswerTheClientNeverAcknowledged`, which reads and discards an
      answer rather than aborting one — MSC4186 lets a client "MUST NOT process any response it
      receives for it", so the endpoint is not owed a broken socket to prove the point — and
      verified to fail on the previous code at all three of its assertions.
      One claim of the report above was wrong, and the correction matters for the next reader:
      **`limited` is not missing from this server.** Measured again, a room sent with a window
      cut short of what the room holds does carry `limited: true`. What the lab's log showed was an
      answer with no room in it at all — nothing to be limited about. Now that the room is sent
      again, the flag arrives with it, and the assertion is in the new test.
      Why it matters outside a test: any client that backgrounds an app closes its long-poll
      mid-flight, which is the normal way a phone stops syncing. A message that arrives in the
      moment the server is answering goes missing from that device's timeline for good, and the
      client has no flag to notice it by.
- [ ] Soft delete is a standing trap for those 37 models, and it leaks: every soft-deleted row is
      kept forever, invisible to every read and still occupying its unique index. Worth one change
      of shape rather than one more fix — either the models behind a unique index stop embedding
      `gorm.Model`, or maintenance gains a sweep that really deletes what `deleted_at` marks.
      Found while fixing the sliding sync restart, 2026-11-27.
- [x] Simplified sliding sync (MSC4186) at `/v4/sync` and the `org.matrix.msc3575` path, with the five extensions (step 22).
      Since 2026-11-22 `pos`, `timeout` and `set_presence` are also read from the query string where the body leaves
      them out, which is what a matrix-rust-sdk client sends — see the finding of that afternoon.
- [x] Sliding sync read the way a proxy-era client writes it (2026-11-22): `required_state` as `[type, state_key]`
      pairs or `"type|state_key"` strings beside the MSC object, `ranges` beside `range`, the `is_invite` filter name
      beside `is_invited`, and the three parameters in the query string beside the body. Measured against ruma 0.25.2
      and asked for by smaltino's author. Read from the request only — an answer is written in one shape, the MSC's.
- [x] Stripped state always carries `state_key` (2026-11-23): it is **Required** by the spec and `omitempty`
      erased it for `m.room.create` / `m.room.name` / `m.room.join_rules`, whose state key is `""` — ruma dropped the
      events, so an invitation arrived nameless on every path. `/versions` also advertises
      `org.matrix.simplified_msc3575.stable` beside the unstable flag, which is how matrix-rust-sdk chooses
      `POST /v4/sync` over the unstable URL. Both measured, `TestSlidingSyncStrippedStateCarriesAStateKey`.
- [x] Sliding sync delivery bugs from smaltino's lab, 2026-11-24, three in a row: the ephemeral extensions now cover
      the connection's window rather than only the rooms the response happened to report (typing, read markers and room
      tags were unreachable and the long poll timed out); `limited` reads what the client missed since the last sync
      instead of the room's depth (one new message no longer resets a client's timeline); and a widened
      `required_state` reaches the client, with the connection's record of shown state made cumulative so sending old
      state once does not mean sending it again every round. `TestSlidingSyncEphemeralSectionsWakeTheLongPoll`,
      `TestSlidingSyncLimitedMeansMissedEvents`, `TestSlidingSyncSubscriptionSendsTheStateItJustStartedWants`.
- [x] A private read receipt (`m.read.private`) is delivered only to the user who sent it (2026-11-24). It had been
      stored right and delivered to the whole room in every sync shape; the viewer is now a parameter of the one
      function that builds `m.receipt` ephemeral events, and federation was measured to have been clean already.
      `TestPrivateReadReceiptReachesOnlyItsOwner`.
- [x] Two answers fixed 2026-11-24, both from the same lab: presence of a user who does not exist is
      `404 M_NOT_FOUND` rather than an idle-looking `200` with `last_active_ago: 0`, and `GET
      /room_keys/keys/{roomId}` answers `200 {"sessions": {}}` for a room with nothing backed up, leaving the 404
      for a backup version that does not exist — the request a restoring client makes for every room it is invited to.
- [x] `POST /search` speaks the specification (2026-11-25). It had been built on a draft this repository
      invented — terms read from `search_key`, answers shaped as `hits`/`limits`/`groupings` — so every client
      following the published request was told no search term had arrived. Terms, the filter with its `limit`,
      `keys` (through `json_extract`), both orderings, `next_batch` from body or query, and `event_context`
      windows now follow it, and one result carries the event itself. A term is a list of words, MSC2675 applies
      to search the way it does to `/messages`, and the invented body is gone. `Complement/TestSearch` green; six
      search tests rewritten.
- [x] Batch tokens name a stored position, never the counter that hands positions out (2026-11-25). The counter
      advances before the row carrying the position is stored, so a sync reading in that window answered from a
      position it had not seen the change of and every later token skipped it — measured as one bound reading no
      changes and, a round later, one. `TestSyncAnswersFromAStoredPosition`; lab-confirmed the same day: the
      reporter's repro lost 0 of 36 accounts against 2 of 12 on the previous release, and their core suite went
      from 53 to 55 of 78 with the two load-dependent failures passing.
- [x] The four default override rules that v1.11 defines and this server never seeded
      (reported 2026-11-26 by the author of smaltino, fixed the same day; v0.2.19).
      `GET /pushrules` published eight override rules where v1.11 defines twelve: `.m.rule.is_user_mention`
      and `.m.rule.is_room_mention` (v1.7), `.m.rule.room.server_acl` (v1.4) and
      `.m.rule.suppress_edits` (v1.9). What a person felt was the switch an Element account uses
      for "notify me when the room is mentioned" answering `404 M_NOT_FOUND`, and their core suite
      failing on a mention that arrived without its highlight. Four things had to move together:
      1. `internal/push` grew `event_property_is`, `event_property_contains` and
         `sender_notification_permission`, and a property-path reader that honours the escaped dots
         of the appendices — these rules read `content.m\.mentions.room`, one property called
         `m.mentions`. `Matches` takes a `push.Context` now, because a condition can name six things
         about a room and a seventh positional parameter reads as a mistake at every call site.
      2. The four are seeded where the specification puts them, with their conditions **stored**.
         `.m.rule.is_user_mention` carries the recipient's own Matrix ID inside its condition: a
         rule that is a row has no other way to say "me".
      3. Accounts older than a rule are repaired at start, because defaults are rows written once at
         registration and a suite that registers cannot see what that costs a running server.
         `User.PushRulesVersion` names the set an account holds and `RepairDefaultPushRules` adds
         what is missing, once per account per set — which is also what keeps a rule a person
         deleted deleted. The `m.push_rules` account data is republished for the accounts it touched.
      4. Measured over two binaries with one script (`.agent-work/v111/probe.py`, its output in
         `before.txt` and `after.txt` beside it): eight rules and a 404 become twelve and a 200; a
         mention of a user's Matrix ID highlights instead of merely notifying; an `@room` mention
         from a room administrator highlights; and an edit (`m.relates_to.rel_type` of `m.replace`)
         stops notifying at all.
      `TestDefaultOverrideRulesAreTheOnesTheServerAdvertises`, `TestMentionsNotifyTheWayTheirRulesSay`,
      `TestAnAccountWrittenBeforeTheRulesIsGivenThem`, and `TestPropertyValuePaths` beside the new
      condition kinds in `TestRuleMatches`. Complement was **not** run for this change: docker is not
      reachable from the session that wrote it, so the 84-of-106 tally above predates it.
- [x] The content rule a Rust client cannot read (reported 2026-11-26 by the author of
      smaltino from the v0.2.19 lab run, fixed the same day; v0.2.20). `.m.rule.contains_user_name`
      is this server's only content rule and it was seeded **without conditions**: `pushRuleWire`
      reads a content rule's `pattern` back out of a stored `content.body` condition, so the answer
      for the content kind carried no `pattern` at all. Ruma — the Rust SDK behind smaltino and
      Element X — stops parsing the **whole** rule set on `missing field 'pattern'` and falls back
      to its own defaults, which is the entire reason a second device of an account stopped showing
      what the first one changed: the account data and both syncs carried the change, and the reader
      threw it away.
      1. The rule is seeded with the condition its pattern is — `content.body` matched against the
         account's own local part, which is what the specification's
         `"[the local part of the user's Matrix ID]"` asks a server to substitute — and both mention
         rules now carry the sound tweak of `default` that v1.11 defines beside the highlight.
         `.m.rule.contains_display_name` is seeded with the one condition v1.11 gives it,
         `{"kind": "contains_display_name"}`, with no key and no pattern. That kind was already
         implemented in the matcher, which is what a person copying the published condition into a
         rule of their own depends on.
      2. `pattern` is published for content rules and for nothing else, and for every content rule:
         one with no pattern to show publishes an empty one, because presence is what the strict
         reader asks for. `.m.rule.roomnotif` therefore no longer publishes a `pattern` beside its
         conditions — the old shorthand looked at the condition and never at the kind.
      3. Existing accounts are repaired. The conditions of a default rule are the one part of it no
         endpoint writes, so `RepairDefaultPushRules` takes the server's own copy back for rules
         flagged `default`, with `defaultRulesVersion` at 3. Actions and the enabled flag are not
         touched, so what a person switched off stays switched off.
      4. A `PUT` of a rule that exists keeps the three things its body never says: the place in the
         rule order, the `default` flag, and — for a default rule — the conditions. Writing the test
         found two bugs the report did not: changing a default rule's actions used to wipe its
         conditions, which turns `.m.rule.suppress_notices` into a rule matching every event, and
         used to clear the flag, which makes a rule of the server a rule of the person in every
         client that asks.
      Refusing a content rule without a pattern was considered and dropped: the request schema of
      `PUT` requires `actions` and nothing else, so a client is allowed to send a content rule with
      conditions and no pattern, and a 400 there would be this server's own rule. What it can
      promise is that its own answer always parses, which is what two and three do.
      Measured against the release the report was made on — same test file, a `v0.2.19` worktree:
      twelve assertions fail there and pass here. No pattern, no sound tweak, a pattern on an
      override rule, a default rule with no conditions left after a `PUT` of actions, `default`
      cleared to false, an account written before the change still reading no pattern, and the
      `m.push_rules` account data without it either.
      `TestContentRulesCarryThePatternTheirKindRequires` and
      `TestADefaultRuleKeepsTheConditionsOnlyTheServerWrites`; `.agent-work/v111/wire.py` prints the
      answer of a fresh account. Complement and `make lint` were unavailable to this session too.
- [x] The three override rules that silenced every notification on a Rust client (reported
      2026-11-26 from the v0.2.20 lab run, fixed the same day; v0.2.21). This one is the cost of the
      item above: as soon as ruma could read the rule set it began to obey it, and the rules it read
      were three override rules published **without conditions** — `.m.rule.member_event`,
      `.m.rule.reaction`, and `.m.rule.invite_for_me` with a `member_count` condition the
      specification does not define. The specification is blunt: "A rule with no conditions always
      matches". An override rule with an empty action list, third in a list of twelve, is an off
      switch; every event a Rust client looked at landed on it.
      Measured by evaluating the published answer the way a client does
      (`.agent-work/v111/rules-eval.py`, the specification's algorithm: override, content, room,
      sender, underride; first match wins, last underride wins):

      | event | on v0.2.20 | on v0.2.21 |
      |---|---|---|
      | a plain message | `.m.rule.member_event`, `dont_notify` | `.m.rule.message`, notify + sound `default` |
      | an encrypted message | `.m.rule.member_event`, `dont_notify` | `.m.rule.encrypted`, notify + `count` |
      | an invite for the recipient | `.m.rule.member_event`, `dont_notify` | `.m.rule.invite_for_me`, notify + sound `default` |
      | an invite for somebody else | `.m.rule.member_event`, `dont_notify` | `.m.rule.member_event`, `[]` |
      | a reaction | `.m.rule.member_event`, `dont_notify` | `.m.rule.reaction`, `[]` |

      What it took:
      1. Store the conditions v1.11 defines, naming the recipient where the specification names the
         recipient: `type` = `m.room.member` for the member rule, `type` = `m.reaction` for the
         reaction rule, and `type` + `content.membership` = `invite` + `state_key` = the account's own
         Matrix ID for the invite rule. The two silence rules get the specification's empty action
         list, the invite rule `notify` + sound `default`. `member_count` as a condition of its own is
         not in the specification and is gone.
      2. Stop matching those two by identifier in `Matches()`. They are conditions now, and an empty
         action list is what keeps a client asleep — which a client evaluating the published rules
         itself has to be able to reach.
      3. Repair the accounts again, with `defaultRulesVersion` at 4. A default rule's conditions are
         the server's and are taken back always; its actions are the person's and are taken back only
         while the row still holds exactly what this server seeded for it (`seededWrongActions`),
         which is the one case in which the server can tell nobody chose them. That is what gives the
         invite rule its sound and the silence rules their empty lists without undoing a settings
         screen.
      4. `.m.rule.master` publishes the empty action list of the specification instead of
         `dont_notify`. It is the one rule the specification defines without conditions, and it is
         switched off by default for the reason this item is about.
      `TestTheRulesThatSilencedEverythingCarryConditions` ends on the invariant, the check that would
      have caught this before a client did: **no enabled override rule is published without
      conditions.** `TestAnAccountWrittenBeforeTheConditionsIsGivenThem` covers the same rules on an
      account written by the previous release, including the rule whose actions that account had
      changed and keeps. Six rows in `TestRuleMatches`, one of which pins the divergence that hid all
      of this: this server reads a rule without conditions as matching only underride rules, where
      the specification has it match everything — so this server never saw the silence it published.
      Complement and `make lint` were unavailable to this session too.
- [x] A delete that did not delete, and a gateway body written from an example instead of from
      the table (measured 2026-11-27 by the lab on v0.2.23; fixed for v0.2.24).
      `POST /_matrix/client/v3/pushers/set` with `{"app_id":…, "pushkey":…, "kind":null}` — which
      is what the Rust SDK sends for `PusherAction::Delete` — answered 200 and left an **empty
      http pusher** where a working one was: `active: true`, no `data.url`, no display names.
      `kind` was read as a string, a JSON null is not a string, and the request therefore landed
      in the register path, which overwrites the row. The specification names that field as the
      verb of the request: "`null` deletes the pusher". Now a null or empty `kind` deletes, the
      two-key short form keeps deleting because that is what it has always answered here, and a
      body that names more than the scope while leaving `kind` out is refused with
      `M_INVALID_PARAM` instead of guessed at — a wrong guess in either direction costs a person
      their notification endpoint. Tests: `TestPusherKindNullDeletes`.
      The other half was the request this server sends. The specification expects "all of the
      event-related fields in the `/notify` request", and mine had been written from that
      section's example rather than its field table: no `room_name`, no `sender_display_name` (so
      every banner on a locked screen said "Message", because a backgrounded app has no room to
      read a name out of), no `user_is_target`, `counts` printing a zero the table says to omit,
      and `devices[].data` carrying the pusher's `url`, which that table excludes in so many words
      — "minus the `url` key". Tests: `TestPushGatewayNamesTheRoomAndTheSender`,
      `TestPushGatewayCountsOmitZero`.
      One divergence deliberately kept and recorded: `tweaks` is a dictionary in the type table and
      the example, and a list of `set_tweak` objects in everything Synapse sends and Sygnal reads.
      The list stays, because a gateway that is not the example is the one that has to parse it.
- [x] An invite now reaches the push gateway of the person it invites (measured 2026-11-26;
      re-measured 2026-11-27 against v0.2.23, where the lab named the assertions it waits for;
      the go came from the operator on 2026-11-27; fixed for v0.2.26). `notifyParticipants` had
      returned for every event that was not `m.room.message`, `m.room.encrypted` or `m.sticker`,
      so a membership change was never judged against the rules of anybody — which left the
      `.m.rule.invite_for_me` that v0.2.22 finally gave its conditions unread by this server.
      What the fix had to answer first was not the payload but the list: "homeservers process
      push rules for each of the local users in the room (excluding the sender)", and the person
      an invitation is for is not in the room — the invitation is what puts them in it. So a
      membership event adds its own `state_key` to the names that are asked, and every other
      membership change travels the same road and stays quiet, because `.m.rule.member_event`
      matches it with an empty action list. Two consequences worth naming: an invitation is a
      notification row now, so `counts.unread` on a room's first message reads 2 rather than 1
      ("the number of unacknowledged notifications" counts the invitation, which the app has
      indeed not acknowledged); and `GET /notifications` lists it, without a highlight, because
      v1.11 gives `.m.rule.invite_for_me` a notify and a sound and no highlight tweak.
      The disclosure asked about before building: a push body carries `room_name`, so judging an
      invite means this server tells that person's gateway — and through it a push provider — the
      name of a room they are only invited to. Synapse does this, the lab's test asserts it, and
      the alternative is an invitation that arrives as a silent badge. Said here rather than
      found later. What arrives, from the lab's own steps against a real binary
      (`.agent-work/v111/push-e2e.py`, scenario three): `type: "m.room.member"`,
      `user_is_target: true`, `content.membership: "invite"`, `room_name: "Kiln"`,
      `sender_display_name`, and the `sound` tweak. Measured on the same run: a join about
      somebody else knocks at nobody, and the message that follows still knocks. Three compat
      tests added (`TestPushGatewayIsKnockedAtForAnInvite`,
      `TestPushGatewayIsQuietForAMembershipAboutSomebodyElse`, and the invitation now expected in
      `TestUserScript`), and the four delivery tests that read "the first knock that arrives"
      were changed to read the knock of the event they are about — an invitation now arrives
      before a room's first message, so "first" had quietly stopped meaning "the message".
- [ ] A rule without conditions always matches, and this server disagrees (spun off from the item
      above on 2026-11-26; not built). `Matches()` reads an empty condition list as matching only for
      underride rules; the specification has it match every event. The consequence is two-sided, and
      both sides were measured on 2026-11-26: a person writing an override rule without conditions to
      mute everything gets silence on a Rust client and a server that keeps notifying, and the rules
      this server published without conditions silenced every event on that client while nothing here
      noticed — which is the incident above, and why `TestRuleMatches` now pins the behaviour and
      `TestTheRulesThatSilencedEverythingCarryConditions` enforces the invariant instead. Following the
      specification means a rule that is switched on and names no condition matches everything, so the
      change wants a Complement run it cannot get from a session without docker, and it wants the
      default set read once more first: `.m.rule.master` is the specification's own condition-less
      rule, and this server also reads it as an off switch that is never thrown.
- [x] The whole default rule set, compared with the definitions the specification prints
      (measured 2026-11-26, after the third client report in a row was about rule data rather than
      about behaviour; fixed the same day; v0.2.22). Three releases had been opened one rule at a
      time by a Rust client, so this time the published answer was compared with the specification
      as a whole: `.agent-work/v111/spec-audit.py` reads the JSON definitions out of the
      "Predefined Rules" section and diffs them, conditions and actions, against `GET /pushrules`.
      Eight deviations came back, six of them never reported:

      | rule | published here | v1.11 defines |
      |---|---|---|
      | `.m.rule.room_one_to_one` | member count 2 | member count 2 **and** `type` = `m.room.message` |
      | `.m.rule.message` | `content.msgtype` `m.*`, notify + sound `default` | `type` = `m.room.message`, `notify` |
      | `.m.rule.encrypted` | notify + `count` | `notify` |
      | `.m.rule.roomnotif` | one `@room` condition, `dont_notify` | that condition **and** `sender_notification_permission`, notify + highlight |
      | `.m.rule.tombstone` | `dont_notify` | notify + highlight |
      | `.m.rule.suppress_notices` | `dont_notify` | `[]` |
      | `.m.rule.master` | no `conditions` field | `"conditions": []` |

      The first row is what the room reported: an underride rule that speaks of a message and names
      no type matches a name change, a topic change and somebody else's call in a room of two —
      seven "Room updated" announcements in one test. Measured by walking the published answer with
      the specification's algorithm (`.agent-work/v111/rules-eval.py`), in a room of two from an
      ordinary member: a name change and a topic change went from `.m.rule.room_one_to_one` with
      notify and a sound to no rule at all, and an encrypted message from that same rule to
      `.m.rule.encrypted_room_one_to_one`, which is the rule written for it.

      Two of the seven change what this server itself does, and both are the specification's doing:
      a plain message in a group room now carries no sound tweak (`.m.rule.message` is `notify`, and
      the sound of a room is the person's choice), and an `@room` in a body from a moderator now
      highlights the way `m.mentions.room` does.

      `TestPublishedDefaultRulesAreTheSpecificationsDefinitions` is that audit inside the suite: a
      table of all eighteen definitions, emitted from the specification's own JSON by
      `.agent-work/v111/gen-rules-table.py`, compared field for field, with the two rules this
      server added of its own named as the only permitted extras. It fails on a single reverted
      tweak, which is the point: four reports and three releases went into rules that a comparison
      of the whole set catches in one go. The repair pass runs again at `defaultRulesVersion` 5,
      taking actions back only where a row still holds what this server seeded (`seededWrongActions`
      grew to the nine rules touched since), so nobody's settings screen is undone.

      Read beside it: `OrderRules` and `Matches` pick the **first** matching rule of a kind, where
      Synapse keeps the **last** for underride rules. The specification only says rules of a kind
      carry an ordering priority and the highest wins, and never says which end of the list that
      is. ruma agrees with this server, which is how the room's own evaluation came out the same
      way; a gateway written to Synapse's reading would pick `.m.rule.message` where ruma and here
      pick `.m.rule.room_one_to_one`. Recorded rather than changed.

- [x] A call for somebody else rang, and the reason was not the call rule (measured 2026-11-26;
      resolved the same day by v0.2.22; corrected the same day by the report). `woken_for_a_ring`
      was failing, its name says a call, and I concluded from the name that it sent an
      `m.call.invite` whose `party_id` named another user — which would have been unfixable in rule
      data, because v1.11's `.m.rule.call` matches `type` = `m.call.invite` and nothing on that event
      says whom the call is for. smaltino corrected it: the test sends
      `org.matrix.msc4075.rtc.notification`, and that event **does** carry an `m.mentions` property,
      so the mention rules read it fine. What made it fail was `.m.rule.room_one_to_one` without its
      `type` condition — the first row of the audit above — and the test passes on v0.2.22. Nothing
      to change on either side, and `.m.rule.call` stays exactly as the specification defines it.
      The lesson is the one about sampling: a test's name is not its request, and a conclusion drawn
      from the name is worth as much as the name.
- [ ] The rest of what v1.17 says the default rules are (split off from the v1.11 item above
      on 2026-11-26; not built). What is left is what a newer specification *changes* rather than adds,
      and the report agrees v1.11 may keep it: `.m.rule.contains_display_name`, `.m.rule.roomnotif`
      and `.m.rule.contains_user_name` are deprecated but still defined, while `.m.rule.default` and
      `.m.rule.notice` are seeded here and are in no ruleset at all. Read off the rules as this
      server publishes them: `.m.rule.notice` is still hard-coded in `Matches()`, so it publishes a
      condition it does not obey — the cleaner reason to delete it is that it is in no ruleset of the
      specification at all, which the audit of
      2026-11-26 now prints on every run of the compatibility suite; `.m.rule.master` is read as
      "never matches" where the specification has it match every event with an empty action list,
      which is exactly what makes switching it on the way to
      turn an account quiet.
- [x] `POST /account/deactivate` answers with the body the specification has (2026-11-25). It did the
      work and answered three Synapse-legacy keys (`id_server`, `3pids_disconnected_json`,
      `unbind_credentials`) while leaving out the **required** `id_server_unbind_result`, so the Rust SDK
      could not read the answer and a client reported failure for an account that was deleted. The value is
      `success`: `account_deactivation.yaml` says it "must be `success` if the homeserver has no identifiers
      to unbind for the user", and Lattice stores no identifiers at all — `no-support` is for an identifier
      that failed to unbind. The legacy keys are gone, and `POST /account/password`, `/logout` and
      `/logout/all` now answer `{}` as their schemas name no fields.
      `TestAccountAnswersCarryWhatTheSchemaNames`.
- [x] `POST /account/password` answers a request without credentials with the interactive auth
      challenge (2026-11-25). It answered `403 M_FORBIDDEN "the old password was incorrect"`, and a
      client that follows the specification sends that bare request first and only asks the person
      for the old password after a `401` — so the change stopped there, blamed the client's own
      password and never asked for it. Every refusal of the endpoint is a challenge now
      (`authorizePasswordStage`, cut out of the cross-signing exchange so both bodies match),
      including a wrong `auth` and a wrong deprecated `old_password`. `TestChangePasswordInteractiveAuth`.
- [x] `timestamp_to_event` takes the epoch as an answer to search from, not as bad input
      (2026-11-25). `ts <= 0` was the guard on both the client side and the MSC3030 federation
      side, so `ts=0` — the epoch, before everything in the room, and what a client asks for
      when it wants the first event — came back `400 M_INVALID_PARAM` where `ts=1` answered
      normally. Absence and zero are different questions now: `numberFieldOK` reports whether a
      number was there, `numberField` keeps answering 0 when it was not.
      `TestTimestampToEvent`, `TestAPeerCanNameAnEventByTimestamp`.
- [ ] Sliding sync answered the way a stock-0.19 client reads it: `invite_state` where MSC4186 writes `stripped_state`,
      and the `notification_count`/`highlight_count` the MSC deleted. Not built, because that puts a superseded field in
      every answer of the endpoint rather than tolerating one request. The fix belongs in ruma. Revisit if ruma does not
      move and a real user needs it — then: unstable path only, behind a config name, the dialect a connection arrived
      in logged once. Narrowed 2026-11-23: smaltino no longer needs it (own SDK copy, reads `/versions`, takes
      `POST /v4/sync` on the stable flag); the remaining audience is Element X and anything else on unpatched
      matrix-rust-sdk 0.19.
- [x] Room version 12 understood in both directions — hashed room ids, `additional_creators`, creators-privileged rules, state resolution v2.1, stripped state as full events (step 21). Choosing v12 as the *default* is a decision, not a piece of work.

### F. Operations and quality
- [ ] `lattice import-synapse`: move an account off Synapse instead of asking its owner to start over —
      the password they already type, the device ids and key material they already have, the secrets and
      backup and push configuration already stored. Planned in full in [IMPORT-PLAN.md](IMPORT-PLAN.md)
      (mapping, safety rules, M1..M8, what it deliberately does not do) and run through as an operator
      runbook in [MIGRATE.md](MIGRATE.md). **M1-M8 are built** on branch `import-synapse`: the report,
      the account and profile, the password, the devices and keys, the client's own data (account data
      with its SSSS secrets, and the server-side key backup with the signature check that tells a usable
      one from a pile of ciphertext), push (the rules with the switch that lives in a table of its own,
      and the endpoints — tested by watching a message reach the gateway URL the app registered with the
      old server), saved filters under the ids clients hold, and `-sessions`, which carries the source's
      access tokens so an open client stays signed in — a session row is the authority for a token this
      server did not sign, `/logout` still kills it, and no default run writes a credential because the
      section is opt-in. M8 is `-verify`: twelve questions per account, read from the same predicates
      the writer uses so it cannot call a deliberate omission a hole, exit non-zero on any difference,
      `-json` as one document, with a pool that shrank and rows this server gained said as notes.
      M10 is `rooms`, added by the acceptance criterion: the memberships the source counts, each room's
      current state copied byte for byte, and every member's row — because a room without power levels
      cannot be spoken in and a room whose peers are unknown has nobody to send to. Measured on the live
      source: 50 memberships and 377 state events across six accounts, a message sent into an imported
      room authorised and back on the next sync, `-verify` clean. Related fix the criterion forced: an
      unreadable `since` token answers `M_UNKNOWN_POS` now, so a carried client recovers instead of
      erroring.
      What is left is M4's announce step, the `uq_otk_user_device_key` migration, and past-events
      retrieval for scrolling back: reachability, one index, and the history an honest runbook promises
      not to have.
- [ ] `import-synapse` announces nothing: the imported keys are stored, and no `m.device_list_update`
      EDU is queued, so peers and the person's other devices hear about them only when one of those
      devices next uploads a key. The run says so out loud. The step needs a small exported hook on
      `*Service` (the importer is a CLI over a `persist.Database`, and `queueDeviceListForDestinations`
      is unexported) plus `-no-notify`, and then the two exit criteria that wait on it: a second Lattice
      in a test federation re-querying the imported keys, and the master → self-signing → device chain
      verifying in Element.
- [ ] A one-time key and a fallback key of one device can share an id, and Lattice cannot hold both.
      A device's pool and its fallback keys come from two olm accounts, each counting from zero, so a
      source carries `AAAAAAAAAAw` twice; `one_time_keys` keeps both kinds under
      `uq_otk_user_device_key (user_id, device_id, key_id)`, so the second write silently converts an
      available key into a fallback one — and a claimed fallback row could be brought back to life,
      which is the part that matters for security rather than for tidiness. `import-synapse` works
      around it (the pool keeps the id, the fallback is reported). The fix is a unique key that
      includes `fallback`, which needs dropping the old index in a migration, and a test that uploads
      a pool key and a fallback key under the same id and expects both to be readable.

- [ ] MSC4508 remembers scope, Lattice does not. A room that (re-)enters a list's range owes the client its **current**
      typing state, and a room that drops out owes nothing further - which needs the connection to remember what it has
      put in scope. Lattice answers changes since `pos` for whatever is in the window now, so a typing state that was
      already true when a room slid into range can go unsent until the next change. Same hole for re-enabled extensions.
      The scope itself is right since 2026-11-24; this is the bookkeeping on top of it.
- [ ] MSC4551's "Which receipts" rules. A room entering scope owes the client its *initial* receipts — the receipts on
      the events this response's timeline carries, plus the requesting user's own receipts of every type and thread,
      always — and the timeline receipts again whenever the room's entry says `expanded_timeline`. Lattice answers only
      what changed since the request's `pos`, so a client learns other members' markers but never its own read position
      on events outside the window: unread counters and cross-device read markers are the parts that quietly stay wrong.
      The same MSC also wants `M_UNKNOWN_POS` rather than a silent partial subset when a room has re-entered scope.
- [ ] MSC4548's two remaining rules, then its flag. Enabling the extension for the first time on a connection must
      return **all** global account data (its changelog point 2 counts Synapse's "changed since `pos`" as the deviation),
      and a room that enters scope for the first time owes all of *its* account data rather than the changes since
      `pos`. Lattice does neither, so `org.matrix.msc4548.stable` is deliberately not advertised while the other four
      extension flags are. The shape itself is right: `{type, content}` per entry, one entry per type, and
      `m.push_rules` in the list since 2026-11-24.
- [ ] Transfer push rules across a room upgrade (MSC2313). Upgrading a room must carry the `room`-kind rule of the old
      room id over to the new one; `TestPushRuleRoomUpgrade` now reads the `m.push_rules` account data and fails on
      exactly this, waiting for a rule naming the new room id. Measured 2026-11-24, log kept in
      `.agent-work/pushacct/run2.log`.
- [ ] Audit the answers for the nil-collection class once more, by construction rather than by report: `grep -n "omitempty"
      internal/matrix/*.go` next to the spec tables, plus every `map[string]any` an extension builds. Two of the three
      found so far (`state_key`, `device_unused_fallback_key_types`) came from clients, not from a reading of the code.
      A helper that fails a `Required` list/map field that arrived nil would catch the third in the existing tests.
- [ ] Message retention (`m.room.retention`), fuzz targets, a load harness.
- [ ] Room-version upgrade that carries the state across (the reference passes it, we do not).

### G. Video calls

- [x] The LiveKit / MatrixRTC plan and its L-steps: [RTC-PLAN.md](RTC-PLAN.md). **L1..L5 are built on
      branch `rtc-livekit`** (2026-12-05): the SFU is announced, tokens are signed with the MSC4195
      grants, `sticky_duration_ms` and the `sticky.events` sync section carry MSC4354, a room is born
      with its `m.call#room` slot open, the LiveKit room is created before a token is handed out, the
      participant-joined webhook re-checks membership, and a reconcile pass clears the SFU every
      minute. Legacy is not supported by decision: no `/sfu/get`, no `rtc_foci` in `.well-known`, no
      unstable route twins — which means **the Element Call on this host has to be new enough** or
      calling stays on `synapse-livekit`.
- [ ] The same branch's M1 gate: two accounts and one browser each, in a real call against a real
      SFU — audio, a late joiner seeing them, a ban ending it mid-call, and a restart of each side.
      Nothing in this repository puts media on a wire; the stand-in SFU proves the decisions, not the
      RTP.
- [ ] L6's tweede helft: MSC4195's `delegate_delayed_leave`, zodat de server het levendhouden over
      neemt van de verbinding van de cliënt. MSC4140 zelf is gebouwd (2026-12-05) — de dode man's
      schakelaar werkt dus, maar alleen zolang de cliënt zelf zijn timer aanhoudt.

### H. Questions the `retry` audit left open

Eight of its 53 open items were neither closed here nor queued, because they are questions rather
than tasks. Each is listed with the probe that settles it. Full reasoning:
`.agent-work/retired-retry-line-20261109/TASK-AUDIT-20261120.md` (scratch, not in git — this list is
the copy that survives).

- [x] **T-4014 — the re-marshal bug class.** Audited 2026-11-22. `retry`'s version cannot happen here:
      `matrix.Event.MarshalJSON` serves the stored bytes whenever `Stored` is set, and exactly one loader
      fills it. The named endpoints answer through that loader, so they are fine. What the audit found
      instead is the store path: `internal/service/fedapply.go:328` and `:546` write the event's `JSON`
      column with `matrix.Encode` — `json.Marshal`, HTML-escaping `&`, `<` and `>` — where the create path
      uses `matrix.CanonicalJSON`. Measured: canonical reproduces the bytes it is given, `Encode` does not.
- [x] **The fix for T-4014, and the test that makes it stick.** Landed 2026-11-22: `signedForm()` in
      `internal/service/fedapply.go` writes both call sites with `matrix.CanonicalJSON`, and
      `TestAnArrivingEventIsKeptInTheFormItWasSignedIn` (`tests/federation/intake_test.go`) delivers an event
      reading `Tom & Jerry <3> a<b` across the two-server cluster and compares what each server kept. Reverted
      to `matrix.Encode` it fails on both of its byte checks, so it is the test and not a certificate. Rows
      stored before this cannot be repaired — the original bytes were never kept.
- [ ] **T-4068 — does `/members` stream?** MSC4222 wants membership as a stream with `from`/`to`;
      `internal/api/routes.go:87` serves a roster. One request against a live server with a `from`/`to`
      pair settles whether it streams at all. Feeds the MSC4222 entry in queue B.
- [ ] **T-4105 — can a room be upgraded *into* version 12?** `POST /upgrade` with
      `room_version=12` on a room carrying `additional_creators`, then check the new room's auth
      events. We claim v12 is understood both directions; this path has never been exercised. Neighbour
      of the upgraded-room decision above.
- [ ] **T-2005a — is our state resolution compared to another implementation's answers?**
      `tests/unit/stateres_test.go` holds our own cases only. A shared-fixture run against
      `gomatrixserverlib`'s resolver is the evidence RTC-356 wants. The heaviest of the eight.
- [ ] **T-4090 — is left-room `state` gated per room or per event?** `stateVisibleToOutsider` decides
      per room. Overlaps `TestLeftRoomFixture`, called "one check away", and history visibility.
- [ ] **T-4102 — can the single-event accept path authorise against a room's create event when v12
      forbids citing it?** A v12 room whose creator's first event arrives over `/send` answers it.
- [ ] **T-4026 — why did a peer refuse to re-verify our `invite_room_state`?** Needs a second real
      homeserver rather than the Complement mock, and the peer's refusal reason.
- [ ] **T-4040, T-4096b — what do the read paths and the user directory cost?** The performance queue
      already opens with "measure before optimising"; these are two named benchmarks for that baseline.

## How this got here — the 26 steps, one line each

Full record, including what each left open: [STEPS-LOG.md](STEPS-LOG.md).

| Step | What it did |
|---|---|
| 1-5 (2026-11-01) | housekeeping; rate limiting; the client-API correctness tails; batched reads (the N+1 queries); the offline unit suite |
| 6 (11-02) | Federation I — identity, keys, the signed transport |
| 7 (11-02) | Federation II — the event DAG: hashes, signatures, derived ids, `prev_events`/`auth_events`, exact signed JSON |
| 8 (11-02) | Federation III — transactions and EDUs: replay-safe log, EDU sinks, per-destination outbound queue, `m.room.server_acl` both ways |
| 9 (11-02) | Federation IV — judging the event that arrived: shape, signature, hash, then the room's rules; soft-fail |
| 10 (11-02) | Federation V — the first honest cross-server join (`make_join`/`send_join`, `make_leave`/`send_leave`) |
| 11 (11-03) | Federation VI — the read side: auth chains, gap filling with `get_missing_events` and `min_depth` |
| 12-13 (11-03) | Federation VII-VIII — names, profiles, the directory, spaces/`/hierarchy`; cross-server E2EE, device lists, to-device, media |
| 14 (11-03) | Federation IX — a two-server suite that does not cheat; the release wrap |
| 15 (11-03) | Federation X — the queue's memory: to-device across a peer outage |
| 16 (11-03) | Federation XI — media: which door, and what the file is called |
| 17 (11-04) | Federation XII — knocking and restricted rooms |
| 18 (11-04) | Federation XIII — the space summary (`allowed_room_ids` over federation) |
| 19 (11-04) | A knock is a question, not a door |
| 20 (11-04) | Authorization: one rulebook for what we sign and what a peer sends |
| 21 (11-04) | Room version 12 — ids as hashes, privileged creators, state resolution v2.1 |
| 22 (11-04) | Simplified sliding sync (MSC4186) |
| 23 (11-04) | MSC2675 — which events of a room a member may see |
| 24 (11-04) | Reading a room you have left; the filters a client asked for; holes closed by fetching named parents by id |
| 25 (11-04) | Lazy loading that is lazy; the people a user asked not to see |
| 26 (11-04) | Reading a room as of a point when its history forked |

## House rules

They live with the other operational knowledge: [FINDINGS.md](FINDINGS.md) (house rules, commands,
the harness gotchas, and what is deferred on purpose). The rules that outlived being written down
once: one endpoint per step with its functional test, tests never beside the code they test, every
deliberate absence answered with a reasoned `M_UNKNOWN`, and a finding recorded where a future
session would otherwise re-derive it.
