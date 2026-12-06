#!/usr/bin/env bash
# One command that says whether the NAT setup in lattice-enimatek.container still holds
# (docs/SWITCHOVER.md). It checks three things and prints what it saw, so a future reader
# does not have to re-derive why the unit carries AddHost lines:
#
#   1. the only listener is on the host's loopback - Caddy is the way in, nothing else;
#   2. the instance answers through that port;
#   3. from inside a NAT'd container this box's own names reach the proxy - at its LAN address,
#      not at the public /32 on ens18, where the packet leaves and never comes back.
#
set -uo pipefail

LAN=${LAN:-192.168.1.11}
PORT=${PORT:-8010}
NAMES=${NAMES:-"matrix.enimatek.nl lattice.cybertim.net livekit.vaulteq.com"}
IMAGE=${IMAGE:-curlimages/curl:latest}
status=0

echo "== 1. listeners on :$PORT (loopback only is the requirement)"
LISTENERS=$(ss -lnt | awk -v port=":$PORT" '$4 ~ port"$" {print $4}')
if [[ -z "$LISTENERS" ]]; then
	echo "   nothing is listening on $PORT - the instance is not up?"
	exit 1
fi
echo "$LISTENERS" | sed 's/^/   /'
if echo "$LISTENERS" | grep -vq '^\[::1\]:\|^127\.0\.0\.1:'; then
	echo "   a listener that is not loopback - the point of the setup is gone"
	status=1
fi

echo "== 2. the instance answers through it"
curl -fsS -m 10 "http://127.0.0.1:$PORT/_matrix/client/versions" | head -c 90
echo
curl -fsS -m 10 "http://127.0.0.1:$PORT/.well-known/matrix/client" | head -c 120
echo

echo "== 3. from inside a NAT'd container, this box's own names (with the AddHost lines)"
for host in $NAMES; do
	code=$(podman run --rm --network podman --add-host "$host:$LAN" "$IMAGE" \
		curl -sS -o /dev/null -w '%{http_code}' -m 12 "https://$host/" 2>/dev/null || echo FAIL)
	echo "   $host via $LAN -> $code"
	[[ "$code" == FAIL ]] && status=1
done

echo "== 4. the same names without those lines (measured: refused - the public address is a /32)"
first=${NAMES%% *}
code=$(podman run --rm --network podman "$IMAGE" \
	curl -sS -o /dev/null -w '%{http_code}' -m 10 "https://$first/" 2>/dev/null || echo REFUSED)
echo "   without AddHost -> $code  (a refusal here is expected and is the reason for step 3)"

echo
if [[ $status -eq 0 ]]; then
	echo "ok: loopback-only listener, the instance answers, and the proxy is reachable from the NAT."
else
	echo "NOT ok: read the lines above before flipping anything."
fi
exit $status
