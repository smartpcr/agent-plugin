#!/bin/bash
# Runs one guarded scenario of Stage 3.8 on Linux, in a user, network and process
# namespace of its own: nothing it starts, listens on or configures outlives it.
#   linux.sh <directory of the built programs> <repository root> update|upload|reload <scenario id> [<planted value>]
set -u
if [ "${UIG_INSIDE:-}" != 1 ]; then
  export UIG_INSIDE=1
  exec timeout -k 15 900 unshare --user --map-current-user --keep-caps --net --pid --fork --kill-child --mount-proc bash "$0" "$@"
fi
built=$1 root=$2 mode=$3
d=$(mktemp -d /tmp/uig-XXXXXX)
trap 'kill $(jobs -p) 2>/dev/null; rm -rf "$d"' EXIT
fail() { echo "fail (preflight: $1): $2"; exit 3; }
within() { for _ in $(seq 100); do "$@" >/dev/null 2>&1 && return 0; sleep 0.1; done; return 1; }

ip link set lo up || fail "service:linux-wsl" "no network namespace of its own"
# The vendor's opted-in test account: a token of this run's own.
UIG_ACCOUNT_TOKEN=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
export UIG_ACCOUNT_TOKEN
"$built/rig" serve "$d" 127.0.0.1:8473 127.0.0.1:8474 "$built/feed" >"$d/rig.out" 2>&1 &
within grep -q '^ready' "$d/rig.out" || fail "service:published-release" "$(cat "$d/rig.out")"
export DSH_UPDATE_FEED_URL=http://127.0.0.1:8474 DSH_REQUIRE_SCENARIOS=$4
# The scenarios below run without the namespace's capabilities, as an ordinary user's.
cd "$root/src/harness/internal/testkit/scenarios" || exit 3

if [ "$mode" = update ]; then
  setpriv --inh-caps=-all --ambient-caps=-all "$built/scenarios" -test.v -test.count=1 -test.timeout 10m -test.run '^TestTheUpdateReplacesTheProgramAndRefusesWhatItCannotTrust$'
  code=$?
  echo "uig: scenario exit $code"
  exit $code
fi

# The Chromium of the runner, with the libraries unpacked beside it where the system lacks them.
chrome=
for c in "${DSH_BROWSER:-}" "$(command -v google-chrome chromium chromium-browser | head -1)" \
  "$HOME"/.cache/ms-playwright/chromium-*/chrome-linux64/chrome "$HOME"/cft/chrome-linux64/chrome; do
  for l in "" "$HOME/chromelibs/root/usr/lib/x86_64-linux-gnu"; do
    if [ -x "$c" ] && LD_LIBRARY_PATH=$l timeout 30 "$c" --version >"$d/version" 2>/dev/null; then chrome=$c libs=$l; break 2; fi
  done
done
[ -n "$chrome" ] || fail chromium "no Chromium starts on this Linux; set DSH_BROWSER"
printf '#!/bin/sh\nexport LD_LIBRARY_PATH="%s"\nexec "%s" --ignore-certificate-errors "$@"\n' "$libs" "$chrome" >"$d/chrome"
chmod +x "$d/chrome"
echo "uig: $(cat "$d/version")"

if [ "$mode" = upload ]; then
  # With loopback alone, Chromium says navigator.onLine is false and the page waits for a network.
  ip link add up0 type dummy && ip addr add 10.78.0.1/24 dev up0 && ip link set up0 up || fail chromium "no network interface"
  # The no-op sends no record. It passes only when the endpoint knows the token's account and has it opted in.
  cat >"$d/probe" <<EOF
#!/bin/sh
curl -sS -f -m 20 --noproxy '' --proxy http://127.0.0.1:8473 --cacert "$d/ca.pem" \\
  -H "Authorization: Bearer \$UIG_ACCOUNT_TOKEN" https://vendor.test/v1/logs | grep -F '"uploads":"opted-in"'
EOF
  chmod +x "$d/probe"
  UIG_ACCOUNT_TOKEN= "$d/probe" 2>&1 && fail "service:vendor-upload-endpoint" "the endpoint takes a no-op without the test account"
  sed "s#{ca}#$d/ca.pem#" "$built/route.yml" >"$d/layer.yml"
  export DSH_BIN=$built/dsh-0.5.1 DSH_BROWSER=$d/chrome DSH_VENDOR_UPLOAD_URL=https://vendor.test/v1/logs \
    DSH_TLS_PROXY_URL=http://127.0.0.1:8473 DSH_EXTRA_CA_CERTS=$d/ca.pem DSH_SCENARIO_M5_PROXY_LOG=$d/capture.log \
    DSH_SCENARIO_M5_PROXY_PROBE=https://probe.test/x DSH_SCENARIO_M5_ROUTE=deepseek-official DSH_SCENARIO_M5_MODEL=deepseek-chat \
    DSH_SCENARIO_M5_MODEL_HOST=model.test DSH_SCENARIO_M5_LAYER=$d/layer.yml DSH_SCENARIO_VIEW4_LAYER=$built/upload.yml \
    DSH_SCENARIO_VIEW4_SECRET=$5 DSHTEST_HOSTED_MODEL=$5 DSH_SCENARIO_VIEW4_PROBE=$d/probe DSH_SCENARIO_VIEW4_CLEANUP='echo keep={keep}'
  setpriv --inh-caps=-all --ambient-caps=-all "$built/scenarios" -test.v -test.count=1 -test.timeout 12m -test.run '^TestNothingIsUploadedWithoutConsentAndAnUploadSurvivesAKill$'
  code=$?
  cp "$d/capture.log" "$built/capture.log"
  echo "uig: scenario exit $code"
  exit $code
fi

# The second device: a Chromium in a network namespace of its own, at 10.77.0.2.
unshare --net sleep infinity &
ns=$!
within sh -c "ip link add v0 type veth peer name v1 netns $ns" || fail "service:second-machine-browser" "no second network namespace"
ip addr add 10.77.0.1/24 dev v0 && ip link set v0 up
second() { nsenter -t "$ns" -n "$@"; }
second ip addr add 10.77.0.2/24 dev v1 && second ip link set v1 up && second ip link set lo up
second "$d/chrome" --headless=new --remote-debugging-port=9222 --remote-allow-origins='*' --user-data-dir="$d/second" \
  --no-first-run --lang=en-US about:blank >"$d/second.out" 2>&1 &
second "$built/rig" relay 10.77.0.2:9333 127.0.0.1:9222 >"$d/relay.out" 2>&1 &
within curl -sf -m 2 http://10.77.0.2:9333/json/version || fail "service:second-machine-browser" "$(tail -5 "$d/second.out")"

"$built/rig" cert "$d" 10.77.0.1 || exit 3
{
  sed "s#{ca}#$d/ca.pem#" "$built/route.yml"
  cat <<E
- id: host.listen
  merge:
    bind: 10.77.0.1
    port: 47443
    allowedPeers: [10.77.0.1, 10.77.0.2]
    tls: {certFile: "$d/cert.pem", keyFile: "$d/key.pem"}
E
} >"$d/layer.yml"
export DSH_BROWSER=$d/chrome DSH_SECOND_BROWSER_URL=http://10.77.0.2:9333 HTTPS_PROXY=http://127.0.0.1:8473 NO_PROXY=10.77.0.1,10.77.0.2,127.0.0.1 \
  DSHTEST_HOSTED_MODEL=stand-in-key DSH_SCENARIO_WEBAPP3_LAYER=$d/layer.yml DSH_SCENARIO_WEBAPP3_ROUTE=deepseek-official \
  DSH_SCENARIO_WEBAPP3_MODEL=deepseek-chat DSH_SCENARIO_WEBAPP3_LANG=zh DSH_SCENARIO_WEBAPP3_CLEANUP='echo keep={keep}'
setpriv --inh-caps=-all --ambient-caps=-all "$built/scenarios" -test.v -test.count=1 -test.timeout 12m -test.run '^TestASecondDeviceFollowsTheSessionAndAReplacedHostOffersAReload$'
code=$?
echo "uig: scenario exit $code"
exit $code
