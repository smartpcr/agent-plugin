#!/bin/bash
# The provisioned E5 of TC-22s (DH-E-API-2) when no lab is provided: two network
# namespaces of one rootless user namespace, joined by a veth pair, stand in for
# the lab's two machines: a host namespace (10.9.0.1: dsh, the scenario and the
# TLS proxy) and a browser namespace (10.9.0.2: Chromium, its DevTools relayed
# off its loopback). Both are Linux, so this is no Windows host coverage.
# Nothing in either namespace reaches the other but over that link.
#
# Inputs: E5_DIR (cert.pem, key.pem, spki, layer.yaml, proxy/), E5_HARNESS
# (src/harness), E5_CHROME (the Chrome for Testing version), E5_TEST. The
# scenario's test2json stream goes to stdout, everything else to stderr.
set -euo pipefail
W=$E5_DIR
export PATH=$PATH:/usr/local/go/bin
if [ "${1:-}" != inner ]; then
	exec 3>&1 1>&2
	cache=$HOME/.cache/dsh-e5/$E5_CHROME
	shell=$cache/chrome-headless-shell-linux64/chrome-headless-shell
	if [ ! -x "$shell" ]; then
		mkdir -p "$cache"
		curl -fsSL -o "$cache/s.zip" "https://storage.googleapis.com/chrome-for-testing-public/$E5_CHROME/linux64/chrome-headless-shell-linux64.zip"
		(cd "$cache" && python3 -c 'import zipfile, os
z = zipfile.ZipFile("s.zip")
for i in z.infolist():
    z.extract(i)
    m = i.external_attr >> 16
    if m and not i.is_dir():
        os.chmod(i.filename, m)' && rm s.zip)
	fi
	libs=$cache/root/usr/lib/x86_64-linux-gnu
	if LD_LIBRARY_PATH=$libs ldd "$shell" | grep -q 'not found'; then
		mkdir -p "$cache/debs"
		(cd "$cache/debs" && apt-get download libnspr4 libnss3 libasound2t64 >/dev/null && for f in *.deb; do dpkg-deb -x "$f" ../root; done)
	fi
	if LD_LIBRARY_PATH=$libs ldd "$shell" | grep 'not found'; then
		echo "e5: the second machine's Chromium lacks the libraries above" >&2
		exit 1
	fi
	export E5_SHELL=$shell E5_LIBS=$libs GOFLAGS=-buildvcs=false
	(cd "$W/proxy" && GOWORK=off go build -o "$W/e5proxy" .)
	(cd "$E5_HARNESS" && go build -o "$W/dsh" ./cmd/dsh && go test -tags scenario -c -o "$W/scenarios.test" ./internal/testkit/scenarios)
	exec unshare -Urn bash "$0" inner 1>&3
fi

exec 3>&1 1>&2
T=$(mktemp -d /tmp/e5.XXXXXX)
ip link set lo up
ip link add e5a type veth peer name e5b
unshare -n sleep infinity &
B=$!
trap 'kill $(jobs -p) 2>/dev/null; wait 2>/dev/null; rm -rf "$T"' EXIT
for i in $(seq 50); do [ "$(readlink /proc/$B/ns/net)" != "$(readlink /proc/$$/ns/net)" ] && break; sleep 0.1; done
ip link set e5b netns /proc/$B/ns/net
ip addr add 10.9.0.1/24 dev e5a
ip link set e5a up
nsenter --net=/proc/$B/ns/net sh -c 'ip link set lo up; ip addr add 10.9.0.2/24 dev e5b; ip link set e5b up'
nsenter --net=/proc/$B/ns/net env LD_LIBRARY_PATH="$E5_LIBS" "$E5_SHELL" --no-sandbox --no-first-run \
	--remote-debugging-port=9222 --user-data-dir="$T/profile" \
	--ignore-certificate-errors-spki-list="$(cat "$W/spki")" about:blank >"$T/chromium.log" 2>&1 &
nsenter --net=/proc/$B/ns/net "$W/e5proxy" -listen 10.9.0.2:9223 -forward 127.0.0.1:9222 >>"$T/chromium.log" 2>&1 &
for i in $(seq 150); do
	curl -fsS http://10.9.0.2:9223/json/version >/dev/null 2>&1 && break
	sleep 0.2
done
curl -fsS http://10.9.0.2:9223/json/version >&2 || {
	echo "e5: the second machine's DevTools never answered" >&2
	cat "$T/chromium.log" >&2
	exit 1
}

mkdir -p "$T/tmp"
export TMPDIR=$T/tmp DSH_BIN=$W/dsh DSH_SCENARIO_WEB_ARGS=web \
	DSH_SCENARIO_HOST2_ADDR=10.9.0.1:47443 DSH_SCENARIO_HOST2_NAME=dsh-e5.test \
	DSH_SCENARIO_HOST2_PAIR="$W/cert.pem;$W/key.pem" DSH_SCENARIO_HOST2_BROWSER=http://10.9.0.2:9223 \
	DSH_SCENARIO_HOST2_PROXY="$W/e5proxy -listen 10.9.0.1:47444 -prefix /dsh -upstream {upstream} -cert $W/cert.pem -key $W/key.pem" \
	DSH_SCENARIO_HOST2_PROXY_URL=https://10.9.0.1:47444/dsh \
	DSH_SCENARIO_HOST2_LAYER="$(cat "$W/layer.yaml")"
cd "$E5_HARNESS/internal/testkit/scenarios"
set +e
"$W/scenarios.test" -test.v=test2json -test.count=1 -test.timeout=10m -test.run "^$E5_TEST\$" 2>&1 |
	go tool test2json -p github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenarios >&3
exit "${PIPESTATUS[0]}"
