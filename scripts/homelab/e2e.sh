#!/bin/sh

# End-to-end test of an image of this fork.  It starts a real container, runs
# the first-run setup through the HTTP API, sends real DNS queries, and removes
# the container again.  Nothing is kept: the containers have no volumes, they
# listen on 127.0.0.1 only, and the one-time password is never printed.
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
#	METRICS_PORT    host port for the metrics page (default 19617)

set -e -f -u

image="${1:?usage: e2e.sh IMAGE}"
expect_version="${EXPECT_VERSION:-}"
dns_port="${DNS_PORT:-15353}"
web_port="${WEB_PORT:-13000}"
metrics_port="${METRICS_PORT:-19617}"
readonly image expect_version dns_port web_port metrics_port

name="dns-home-e2e-$$"
name_plain="dns-home-e2e-plain-$$"
base="http://127.0.0.1:${web_port}"
metrics_url="http://127.0.0.1:${metrics_port}/metrics"
user='e2e'
pass="$(openssl rand -hex 16)"
readonly name name_plain base metrics_url user pass

passed=0
failed=0

status_file="$(mktemp)"
metrics_file="$(mktemp)"
readonly status_file metrics_file

cleanup() {
	docker rm -f "$name" "$name_plain" >/dev/null 2>&1 || true
	rm -f "$status_file" "$metrics_file"
}

# A signal must stop the test.  The exit then runs the cleanup.
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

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

# check_not NAME COMMAND... passes when the command fails.
check_not() {
	check_name="$1"
	shift
	if "$@"; then
		bad "$check_name"
	else
		ok "$check_name"
	fi
}

# api METHOD PATH [JSON] calls the HTTP API as the test user and prints the
# body.  The HTTP status is left in the file $status_file.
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

# fetch_metrics saves the metrics page to $metrics_file.
fetch_metrics() {
	curl -s -f -m 5 -o "$metrics_file" "$metrics_url"
}

# metric SERIES prints the value of the first sample in $metrics_file that
# starts with SERIES, for example 'dnshome_dns_queries_total{result="blocked"}'.
# It prints 0 if the page does not have such a sample.
metric() {
	awk -v series="$1" '
		!found && index($0, series) == 1 { print $NF; found = 1 }
		END { if (!found) print 0 }
	' "$metrics_file"
}

# metric_at_least SERIES NUMBER
metric_at_least() {
	[ "$(metric "$1")" -ge "$2" ]
}

# metrics_have TEXT passes when the metrics page contains TEXT.
metrics_have() {
	grep -F -q -e "$1" "$metrics_file"
}

echo "image: ${image}"

docker run -d --name "$name" \
	-e 'DNSHOME_METRICS_ADDR=0.0.0.0:9617' \
	-p "127.0.0.1:${dns_port}:53/udp" \
	-p "127.0.0.1:${dns_port}:53/tcp" \
	-p "127.0.0.1:${web_port}:3000/tcp" \
	-p "127.0.0.1:${metrics_port}:9617/tcp" \
	"$image" >/dev/null

# 1. The binary and the web page that is built into it.

if [ "$expect_version" != '' ]; then
	reported="$(docker exec "$name" /opt/adguardhome/AdGuardHome --version)"
	check "binary reports version ${expect_version}" \
		test "$reported" = "AdGuard Home, version ${expect_version}"
fi

check 'web page answers before setup' wait_for 30 page_is_up
check 'metrics page answers before setup' fetch_metrics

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

# 6. The metrics page (a change of this fork).

check 'metrics page answers without sign-in' fetch_metrics

if [ "$expect_version" != '' ]; then
	check 'metrics show the version' \
		metrics_have "dnshome_build_info{version=\"${expect_version}\",channel=\"release\""
fi

check 'metrics counted the allowed requests' \
	metric_at_least 'dnshome_dns_queries_total{result="allowed"}' 3
check 'metrics counted the blocked requests' \
	metric_at_least 'dnshome_dns_queries_total{result="blocked"}' 2
check 'metrics show the encrypted upstream by scheme and host' \
	metrics_have 'dnshome_upstream_queries_total{upstream="https://dns.cloudflare.com'
check 'metrics counted lookups at the encrypted upstream' \
	metric_at_least 'dnshome_upstream_query_seconds_count{upstream="https://dns.cloudflare.com' 1

blocked_before="$(metric 'dnshome_dns_queries_total{result="blocked"}')"
total_before="$(metric 'dnshome_dns_processing_seconds_count')"
is_blocked e2e-blocked.example || true
# The server counts a request just after it sends the answer.
sleep 1
fetch_metrics || true
check 'one more blocked request adds one to the blocked counter' \
	test "$(metric 'dnshome_dns_queries_total{result="blocked"}')" -eq "$((blocked_before + 1))"
check 'one more request adds one to the histogram' \
	test "$(metric 'dnshome_dns_processing_seconds_count')" -eq "$((total_before + 1))"

# The page has no authentication, so it must not show names or URL paths.
check_not 'metrics do not show a requested name' metrics_have 'wikipedia'
check_not 'metrics do not show a blocked name' metrics_have 'e2e-blocked'
check_not 'metrics do not show the path of an upstream URL' metrics_have 'dns-query'
check_not 'metrics do not show a client address' metrics_have '172.17.'

check 'the metrics listener serves nothing else' \
	test "$(http_code "http://127.0.0.1:${metrics_port}/control/status")" = '404'

# 7. The metrics are off by default.

docker run -d --name "$name_plain" "$image" >/dev/null

plain_web_is_up() {
	docker exec "$name_plain" wget -q -T 2 -O /dev/null http://127.0.0.1:3000/install.html
}
plain_metrics_answer() {
	docker exec "$name_plain" wget -q -T 2 -O /dev/null http://127.0.0.1:9617/metrics 2>/dev/null
}
check 'second container, without the setting, starts' wait_for 30 plain_web_is_up
check_not 'without the setting nothing listens on the metrics port' plain_metrics_answer

echo "passed: ${passed}  failed: ${failed}"

[ "$failed" -eq 0 ]
