# Redactie van deze documenten

De repository is publiek. De documentatie beschrijft een echte uitrol, dus er stonden namen in van
diensten, accounts en machines die van één huishouden zijn. Die zijn vervangen door placeholders. Wat er
**blijft** zijn de dingen waar de documentatie van bestaat: getallen, versies, tijden, HTTP-codes, bronregels,
testnamen en de redenering erachter. Een vindplaats zonder getal is anekdote; een getal zonder vindplaats is
raadselachtig, dus de vindplaats blijft bestaan - onder een neutrale naam.

| placeholder | wat het is |
|---|---|
| `matrix.example.org` | het homeserver-domein van de uitrol (RFC 2606, gereserveerd voor documentatie) |
| `lab.example.org` | de tweede, test-only instantie van dit project, ontmanteld 2026-12-07 |
| `sfu.example.org`, `turn.example.org`, `jwt.example.org` | de SFU, de TURN-server en de retired JWT-service ernaast |
| `peer.example.org`, `peer-b.example.org` | federation-peers die in de metingen voorkwamen |
| `host.example.org` | de machine waarop alles draait |
| `@operator`, `@family-a` … `@family-c`, `@bot-a`, `@bot-b` | de accounts in de metingen: beheerder, gezinsleden, bots |
| `!<room-id>` | een room-id; de id zelf zegt niets en de alias van een privé-kamer al te veel |
| `192.0.2.10` | een LAN-adres (RFC 5721, documentatie-ruimte) |
| `APIredacted00001`, `APIother00000001` | LiveKit key-id's - een id is geen geheim maar hoort bij een secret |
| `/srv/matrix-data` | de opslaglocatie op die machine |
| `lattice-homeserver` | de container- en unitnaam van de instantie op die machine |

Wat niet is geredacteerd: `enimatek-nl`. Dat is de GitHub-organisatie waarin deze repo leeft en daarmee het
adres van het project zelf (`github.com/enimatek-nl/lattice`, `ghcr.io/enimatek-nl/lattice`). Iemand die die
naam eenmaal heeft, kan de domeinnaam van het gezin raden; wat de repo niet meer doet, is hem serveren.

Waar de echte namen wél staan: buiten deze repo, op de machine zelf - `~/iac/docker-compose.yaml`,
`~/.config/*.env` en de scripts en back-ups onder `~/switch` (ook een volledige kopie van de laatste
stand vóór deze redactie: `~/switch/pre-redaction`). De scripts in `deploy/switchover/` zijn hier roodacteerd
en draaien niet onveranderd op een verse clone; de kopieën die de overname echt hebben gedaan staan op die
machine.

Wat deze redactie **niet** doet: de git-geschiedenis herschrijven. Commits en tags vóór 2026-12-07 bevatten
de oude namen nog. Dat is een aparte, dure keuze (force-push, hertaggen, image-revisies die naar een andere
commit wijzen) en is hier niet gemaakt. Wie die schoonheid wil, moet een nieuwe, geschrapte geschiedenis
bouwen en die publiek maken - niet deze overschrijven.

Die keuze is op 2026-12-09 nog eens gemaakt, toen een ander restant opdook: `.complement-build/lattice`,
een gebouwd binary van 21 MB uit de allereerste commit (`51e6a57`). Het is uit de werkboom gehaald en
voortaan genegeerd, maar de blob blijft in de historie staan: één object, één keer, inhoudelijk een build
van precies deze publieke bron. De geschiedenis herschrijven zou 59 tags nieuwe id's geven en elke kloon
- en elk document dat een commit-sha citeert - verouderen; daar weegt die 20,9 MB niet tegenop.
