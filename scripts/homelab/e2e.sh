#!/bin/sh

# End-to-end test of an image of this fork.  It starts a real container, runs
# the first-run setup through the HTTP API, sends real DNS queries, and removes
# the container again.  Nothing is kept: the container has no volumes, it
# listens on 127.0.0.1 only, and its one-time password is never printed.
#
# Usage:
#
#	sh ./scripts/homelab/e2e.sh homelab/dns-home:1.0.3-home.1
#
# Needs: docker, curl, dig, jq, openssl.  Needs internet access, because the
# test resolves real names and downloads the default filter list.
#
# Optional environment:
#
#	EXPECT_VERSION  version string that the binary must report
#	DNS_PORT        host port for DNS (default 15353)
#	WEB_PORT        host port for the web page (default 13000)

set -e -f -u

image="${1:?usage: e2e.sh IMAGE}"
expect_version="${EXPECT_VERSION:-}"
dns_port="${DNS_PORT:-15353}"
web_port="${WEB_PORT:-13000}"
readonly image expect_version dns_port web_port

name="dns-home-e2e-$$"
base="http://127.0.0.1:${web_port}"
user='e2e'
pass="$(openssl rand -hex 16)"
readonly name base user pass

passed=0
failed=0

cleanup() {
	docker rm -f "$name" >/dev/null 2>&1 || true
}
trap cleanup EXIT INT TERM

ok() {
	passed=$((passed + 1))
	echo "PASS  $1"
}

bad() {
	failed=$((failed + 1))
	echo "FAIL  $1"
}

# check NAME COMMAND... runs the command and records the result.
check() {
	check_name="$1"
	shift
	if "$@"; then
		ok "$check_name"
	else
		bad "$check_name"
	fi
}

# api METHOD PATH [JSON] calls the HTTP API as the test user and prints the
# body.  The HTTP status is left in the file $status_file.
status_file="$(mktemp)"
readonly status_file
api() {
	api_method="$1"
	api_path="$2"
	api_body="${3:-}"
	if [ "$api_body" = '' ]; then
		curl -s -m 20 -u "${user}:${pass}" -X "$api_method" \
			-o - -w '%{stderr}%{http_code}' "${base}${api_path}" 2>"$status_file"
	else
		curl -s -m 20 -u "${user}:${pass}" -X "$api_method" \
			-H 'Content-Type: application/json' -d "$api_body" \
			-o - -w '%{stderr}%{http_code}' "${base}${api_path}" 2>"$status_file"
	fi
}

status_is() {
	[ "$(cat "$status_file")" = "$1" ]
}

# resolve NAME prints the first A record that the container gives for NAME.
resolve() {
	dig +short +time=3 +tries=2 -p "$dns_port" @127.0.0.1 "$1" A | head -n 1
}

# wait_for SECONDS COMMAND... retries the command once per second.
wait_for() {
	wait_left="$1"
	shift
	while [ "$wait_left" -gt 0 ]; do
		if "$@" >/dev/null 2>&1; then
			return 0
		fi
		wait_left=$((wait_left - 1))
		sleep 1
	done

	return 1
}

http_code() {
	curl -s -m 5 -o /dev/null -w '%{http_code}' "$1"
}

page_is_up() {
	[ "$(http_code "${base}/install.html")" = '200' ]
}

is_ipv4() {
	echo "$1" | grep -E -q '^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$'
}

is_blocked() {
	[ "$(resolve "$1")" = '0.0.0.0' ]
}

resolves() {
	resolved="$(resolve "$1")"
	is_ipv4 "$resolved" && [ "$resolved" != '0.0.0.0' ]
}

echo "image: ${image}"

docker run -d --name "$name" \
	-p "127.0.0.1:${dns_port}:53/udp" \
	-p "127.0.0.1:${dns_port}:53/tcp" \
	-p "127.0.0.1:${web_port}:3000/tcp" \
	"$image" >/dev/null

# 1. The binary and the web page that is built into it.

if [ "$expect_version" != '' ]; then
	reported="$(docker exec "$name" /opt/adguardhome/AdGuardHome --version)"
	check "binary reports version ${expect_version}" \
		test "$reported" = "AdGuard Home, version ${expect_version}"
fi

check 'web page answers before setup' wait_for 30 page_is_up

script_path="$(curl -s -m 5 "${base}/install.html" | grep -o 'src="[^"]*\.js"' | head -n 1 | cut -d '"' -f 2)"
check 'web page refers to a script' test "$script_path" != ''
check 'the script is served from the binary' \
	test "$(http_code "${base}/${script_path#/}")" = '200'

# 2. First-run setup through the API, as the setup page does it.

setup="$(jq -c -n --arg u "$user" --arg p "$pass" \
	'{web: {ip: "0.0.0.0", port: 3000}, dns: {ip: "0.0.0.0", port: 53}, username: $u, password: $p}')"
api POST /control/install/configure "$setup" >/dev/null
check 'first-run setup is accepted' status_is 200

status_ok() {
	api GET /control/status | jq -e '.running == true' >/dev/null
}
check 'DNS server reports that it runs' wait_for 30 status_ok

check 'API refuses a call without sign-in' \
	test "$(http_code "${base}/control/status")" != '200'

disabled="$(api POST /control/version.json '{"recheck_now": false}' | jq -r '.disabled')"
check 'built-in updater is off' test "$disabled" = 'true'

# 3. DNS answers.

check 'a normal name resolves' wait_for 20 resolves example.com

# 4. Encrypted DNS to the internet (DNS-over-HTTPS).

doh='{"upstream_dns": ["https://dns.cloudflare.com/dns-query"], "bootstrap_dns": ["1.1.1.1", "9.9.9.9"]}'
upstream_test="$(api POST /control/test_upstream_dns "$doh")"
check 'encrypted upstream passes the built-in test' \
	test "$(echo "$upstream_test" | jq -r '[.[]] | all(. == "OK")')" = 'true'

api POST /control/dns_config "$doh" >/dev/null
check 'encrypted upstream is accepted' status_is 200
check 'a name resolves through the encrypted upstream' wait_for 20 resolves wikipedia.org

# 5. Blocking.

api POST /control/filtering/set_rules '{"rules": ["||e2e-blocked.example^"]}' >/dev/null
check 'a custom rule is accepted' status_is 200
check 'the custom rule blocks its name' wait_for 10 is_blocked e2e-blocked.example

api POST /control/filtering/refresh '{"whitelist": false}' >/dev/null
check 'the default filter list blocks an ad name' wait_for 60 is_blocked doubleclick.net
check 'a normal name still resolves' resolves example.org

rm -f "$status_file"

echo "passed: ${passed}  failed: ${failed}"

[ "$failed" -eq 0 ]
