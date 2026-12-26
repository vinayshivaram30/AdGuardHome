#!/bin/sh

# End-to-end test of the synchronization of this fork.  It starts a main server
# and two followers as real containers in a Docker network of their own: one
# follower with the right token and one with a wrong token.  It changes settings
# on the main server through its HTTP API and checks what the followers do.
#
# Nothing is kept: the containers have no volumes, they listen on 127.0.0.1
# only, and the one-time passwords and tokens are never printed.
#
# Usage:
#
#	sh ./scripts/homelab/e2e-sync.sh homelab/dns-home:1.0.3-home.3
#
# Needs: docker, curl, dig, jq, openssl.  Needs internet access, because the
# servers resolve real names.

set -e -f -u

image="${1:?usage: e2e-sync.sh IMAGE}"
readonly image

id="$$"
net="dnshome-e2e-sync-${id}"
main="dnshome-e2e-main-${id}"
fol="dnshome-e2e-follower-${id}"
bad="dnshome-e2e-badtoken-${id}"
readonly id net main fol bad

# Host ports.
main_web=13101
fol_web=13102
bad_web=13103
fol_dns=15354
main_metrics=19711
fol_metrics=19712
bad_metrics=19713
main_sync=19718
readonly main_web fol_web bad_web fol_dns main_metrics fol_metrics bad_metrics main_sync

user='e2e'
main_pass="$(openssl rand -hex 16)"
fol_pass="$(openssl rand -hex 16)"
readonly user main_pass fol_pass

tmp_dir="$(mktemp -d)"
token_file="${tmp_dir}/token"
bad_token_file="${tmp_dir}/bad-token"
page_file="${tmp_dir}/metrics"
readonly tmp_dir token_file bad_token_file page_file

openssl rand -hex 32 >"$token_file"
openssl rand -hex 32 >"$bad_token_file"
token="$(cat "$token_file")"
readonly token

passed=0
failed=0

cleanup() {
	docker rm -f "$main" "$fol" "$bad" >/dev/null 2>&1 || true
	docker network rm "$net" >/dev/null 2>&1 || true
	rm -r -f "$tmp_dir"
}

# A signal must stop the test.  The exit then runs the cleanup.
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

ok() {
	passed=$((passed + 1))
	echo "PASS  $1"
}

bad_result() {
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
		bad_result "$check_name"
	fi
}

# check_not NAME COMMAND... passes when the command fails.
check_not() {
	check_name="$1"
	shift
	if "$@"; then
		bad_result "$check_name"
	else
		ok "$check_name"
	fi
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

# api PORT PASSWORD METHOD PATH [JSON] calls the HTTP API of the server on the
# host port PORT and prints the body.  It fails if the status is not 200.
api() {
	api_port="$1"
	api_pass="$2"
	api_method="$3"
	api_path="$4"
	api_body="${5:-}"
	if [ "$api_body" = '' ]; then
		curl -s -f -m 20 -u "${user}:${api_pass}" -X "$api_method" \
			"http://127.0.0.1:${api_port}${api_path}"
	else
		curl -s -f -m 20 -u "${user}:${api_pass}" -X "$api_method" \
			-H 'Content-Type: application/json' -d "$api_body" \
			"http://127.0.0.1:${api_port}${api_path}"
	fi
}

# api_has PORT PASSWORD PATH JQ_FILTER passes when the response of the GET call
# makes the jq filter true.
api_has() {
	api "$1" "$2" GET "$3" | jq -e "$4" >/dev/null
}

http_code() {
	curl -s -m 5 -o /dev/null -w '%{http_code}' "$@"
}

web_is_up() {
	[ "$(http_code "http://127.0.0.1:$1/install.html")" = '200' ]
}

# setup PORT PASSWORD does the first-run setup of the server on PORT.
setup() {
	setup_body="$(jq -c -n --arg u "$user" --arg p "$2" \
		'{web: {ip: "0.0.0.0", port: 3000}, dns: {ip: "0.0.0.0", port: 53}, username: $u, password: $p}')"
	curl -s -f -m 20 -X POST -H 'Content-Type: application/json' -d "$setup_body" \
		"http://127.0.0.1:$1/control/install/configure" >/dev/null
}

runs() {
	api_has "$1" "$2" /control/status '.running == true'
}

# metric PORT SERIES prints the value of the first sample of the metrics page
# on the host port PORT that starts with SERIES.  It prints 0 if there is none.
metric() {
	curl -s -f -m 5 -o "$page_file" "http://127.0.0.1:$1/metrics" || : >"$page_file"
	awk -v series="$2" '
		!found && index($0, series) == 1 { print $NF; found = 1 }
		END { if (!found) print 0 }
	' "$page_file"
}

# metric_is PORT SERIES NUMBER
metric_is() {
	[ "$(metric "$1" "$2")" -eq "$3" ]
}

# metric_at_least PORT SERIES NUMBER
metric_at_least() {
	[ "$(metric "$1" "$2")" -ge "$3" ]
}

# resolve NAME prints the first A record that the follower gives for NAME.
resolve() {
	dig +short +time=3 +tries=2 -p "$fol_dns" @127.0.0.1 "$1" A | head -n 1
}

follower_blocks() {
	[ "$(resolve "$1")" = '0.0.0.0' ]
}

follower_resolves() {
	resolved="$(resolve "$1")"
	echo "$resolved" | grep -E -q '^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$' && [ "$resolved" != '0.0.0.0' ]
}

echo "image: ${image}"

docker network create "$net" >/dev/null

docker run -d --name "$main" --network "$net" \
	-e 'DNSHOME_METRICS_ADDR=0.0.0.0:9617' \
	-e 'DNSHOME_SYNC_ROLE=main' \
	-e 'DNSHOME_SYNC_ADDR=0.0.0.0:9618' \
	-e 'DNSHOME_SYNC_TOKEN_FILE=/run/secrets/sync-token' \
	-v "${token_file}:/run/secrets/sync-token:ro" \
	-p "127.0.0.1:${main_web}:3000/tcp" \
	-p "127.0.0.1:${main_metrics}:9617/tcp" \
	-p "127.0.0.1:${main_sync}:9618/tcp" \
	"$image" >/dev/null

# start_follower NAME TOKEN_FILE WEB_PORT METRICS_PORT [EXTRA_DOCKER_ARGS...]
start_follower() {
	follower_name="$1"
	follower_token_file="$2"
	follower_web="$3"
	follower_metrics="$4"
	shift 4
	docker run -d --name "$follower_name" --network "$net" \
		-e 'DNSHOME_METRICS_ADDR=0.0.0.0:9617' \
		-e 'DNSHOME_SYNC_ROLE=follower' \
		-e "DNSHOME_SYNC_MAIN_URL=http://${main}:9618" \
		-e 'DNSHOME_SYNC_INTERVAL=5s' \
		-e 'DNSHOME_SYNC_TOKEN_FILE=/run/secrets/sync-token' \
		-v "${follower_token_file}:/run/secrets/sync-token:ro" \
		-p "127.0.0.1:${follower_web}:3000/tcp" \
		-p "127.0.0.1:${follower_metrics}:9617/tcp" \
		"$@" \
		"$image" >/dev/null
}

start_follower "$fol" "$token_file" "$fol_web" "$fol_metrics" \
	-p "127.0.0.1:${fol_dns}:53/udp" -p "127.0.0.1:${fol_dns}:53/tcp"
start_follower "$bad" "$bad_token_file" "$bad_web" "$bad_metrics"

# 1. Before the first-run setup.

check 'main server starts' wait_for 30 web_is_up "$main_web"
check 'follower starts' wait_for 30 web_is_up "$fol_web"
check 'follower with the wrong token starts' wait_for 30 web_is_up "$bad_web"

sync_url="http://127.0.0.1:${main_sync}/sync/v1/bundle"
check 'main server refuses a request without the token' \
	test "$(http_code "$sync_url")" = '401'
check 'main server has no bundle before its setup' \
	test "$(http_code -H "Authorization: Bearer ${token}" "$sync_url")" = '503'
check 'follower waits for its own setup' \
	wait_for 20 metric_at_least "$fol_metrics" 'dnshome_sync_rounds_total{result="not_ready"}' 1
check 'metrics show the roles' \
	test "$(metric "$main_metrics" 'dnshome_sync_role{role="main"}')$(metric "$fol_metrics" 'dnshome_sync_role{role="follower"}')" = '11'

# 2. Setup, each server with a password of its own.

# on_main METHOD PATH JSON changes a setting on the main server.  A refusal is a
# failed check and does not stop the test.
on_main() {
	api "$main_web" "$main_pass" "$@" >/dev/null || bad_result "main server refused: $1 $2"
}

setup "$main_web" "$main_pass"
check 'main server runs after setup' wait_for 30 runs "$main_web" "$main_pass"

# The main server gets addresses for a blocking mode and then goes back to the
# default mode.  The server keeps such addresses, and a follower can never get
# them while the mode is off.  They must not count as a difference.
on_main POST /control/dns_config \
	'{"blocking_mode": "custom_ip", "blocking_ipv4": "192.0.2.77", "blocking_ipv6": "2001:db8::77"}'
on_main POST /control/dns_config '{"blocking_mode": "default"}'
check 'main server keeps the addresses of a blocking mode that is off' \
	api_has "$main_web" "$main_pass" /control/dns_info \
	'.blocking_mode == "default" and .blocking_ipv4 == "192.0.2.77"'

setup "$fol_web" "$fol_pass"
setup "$bad_web" "$fol_pass"
check 'follower runs after setup' wait_for 30 runs "$fol_web" "$fol_pass"

check 'main server sends the bundle with the token' \
	test "$(http_code -H "Authorization: Bearer ${token}" "$sync_url")" = '200'
check 'follower gets in sync' \
	wait_for 30 metric_is "$fol_metrics" 'dnshome_sync_in_sync' 1
check 'addresses of a blocking mode that is off are not a difference' \
	metric_is "$fol_metrics" 'dnshome_sync_section_errors_total{section="dns_settings"}' 0
check 'follower does not have the addresses of the mode that is off' \
	api_has "$fol_web" "$fol_pass" /control/dns_info '.blocking_mode == "default" and .blocking_ipv4 == ""'

# 3. Changes on the main server reach the follower.

api "$main_web" "$main_pass" POST /control/filtering/set_rules \
	'{"rules": ["||e2e-sync-blocked.example^", "# a comment", "||iana.org^"]}' >/dev/null
api "$main_web" "$main_pass" PUT /control/blocked_services/update \
	'{"ids": ["youtube", "tiktok"], "schedule": {"time_zone": "Asia/Kolkata"}}' >/dev/null
api "$main_web" "$main_pass" PUT /control/safesearch/settings \
	'{"enabled": true, "bing": true, "duckduckgo": false, "ecosia": true, "google": true, "pixabay": true, "yandex": true, "youtube": false}' >/dev/null
api "$main_web" "$main_pass" PUT /control/safebrowsing '{"enabled": true}' >/dev/null
api "$main_web" "$main_pass" PUT /control/parental '{"enabled": true}' >/dev/null
api "$main_web" "$main_pass" POST /control/access/set \
	'{"allowed_clients": [], "disallowed_clients": ["192.0.2.77"], "blocked_hosts": ["version.bind", "e2e-refused.example"]}' >/dev/null

check 'follower gets the custom rules' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/filtering/status '.user_rules == ["||e2e-sync-blocked.example^", "# a comment", "||iana.org^"]'
check 'follower gets the blocked services' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/blocked_services/get '(.ids | sort) == ["tiktok", "youtube"] and .schedule.time_zone == "Asia/Kolkata"'
check 'follower gets the safe search settings' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/safesearch/status '.enabled == true and .youtube == false and .duckduckgo == false'
check 'follower gets browsing security' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/safebrowsing/status '.enabled == true'
check 'follower gets parental control' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/parental/status '.enabled == true'
check 'follower gets the access lists' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/access/list '.disallowed_clients == ["192.0.2.77"] and (.blocked_hosts | index("e2e-refused.example") != null)'

check 'follower reports that it is in sync' \
	wait_for 30 metric_is "$fol_metrics" 'dnshome_sync_in_sync' 1
check 'follower counted a round that applied settings' \
	metric_at_least "$fol_metrics" 'dnshome_sync_rounds_total{result="applied"}' 1
check 'follower has no section errors' \
	metric_is "$fol_metrics" 'dnshome_sync_section_errors_total{section="access"}' 0

check 'the DNS of the follower blocks the name from the rule of the main server' \
	wait_for 10 follower_blocks e2e-sync-blocked.example
check 'the DNS of the follower resolves a normal name' wait_for 20 follower_resolves example.com

# 3b. Settings that are lists of items: filter lists, rewrites, clients.

list_url='https://adguardteam.github.io/HostlistsRegistry/assets/filter_4.txt'
default_list_2='https://adguardteam.github.io/HostlistsRegistry/assets/filter_2.txt'
allowlist_url='https://adguardteam.github.io/HostlistsRegistry/assets/filter_3.txt'

on_main POST /control/filtering/add_url \
	"{\"name\": \"E2E list\", \"url\": \"${list_url}\", \"whitelist\": false}"
on_main POST /control/filtering/add_url \
	"{\"name\": \"E2E allowlist\", \"url\": \"${allowlist_url}\", \"whitelist\": true}"
on_main POST /control/filtering/set_url \
	"{\"url\": \"${default_list_2}\", \"whitelist\": false, \"data\": {\"name\": \"Renamed on main\", \"url\": \"${default_list_2}\", \"enabled\": true}}"
on_main POST /control/filtering/config '{"enabled": true, "interval": 12}'

on_main POST /control/rewrite/add \
	'{"domain": "e2e-rewrite.example", "answer": "192.0.2.55"}'
on_main POST /control/rewrite/add \
	'{"domain": "e2e-rewrite-off.example", "answer": "192.0.2.56", "enabled": false}'

on_main POST /control/clients/add \
	'{"name": "E2E TV", "ids": ["192.0.2.201"], "use_global_settings": false, "filtering_enabled": true, "parental_enabled": false, "safebrowsing_enabled": false, "use_global_blocked_services": false, "blocked_services": ["youtube"], "tags": [], "upstreams": []}'
on_main POST /control/clients/add \
	'{"name": "E2E Tablet", "ids": ["192.0.2.202", "aa:bb:cc:dd:ee:02"], "use_global_settings": true, "use_global_blocked_services": true, "tags": [], "upstreams": []}'

check 'follower gets the new blocklist' wait_for 60 api_has "$fol_web" "$fol_pass" \
	/control/filtering/status "[.filters[] | select(.url == \"${list_url}\" and .name == \"E2E list\" and .enabled)] | length == 1"
check 'follower downloaded the new blocklist itself' api_has "$fol_web" "$fol_pass" \
	/control/filtering/status "[.filters[] | select(.url == \"${list_url}\" and .rules_count > 0)] | length == 1"
check 'follower gets the new name and state of a list' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/filtering/status "[.filters[] | select(.url == \"${default_list_2}\" and .name == \"Renamed on main\" and .enabled)] | length == 1"
check 'follower gets the allowlist' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/filtering/status "[.whitelist_filters[]? | select(.url == \"${allowlist_url}\" and .name == \"E2E allowlist\")] | length == 1"
check 'follower gets the update interval of the lists' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/filtering/status '.interval == 12'

follower_answer_is() {
	[ "$(resolve "$1")" = "$2" ]
}
check 'follower gets the rewrites' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/rewrite/list 'map(select(.domain | startswith("e2e-rewrite"))) | length == 2'
check 'the DNS of the follower answers with the rewrite of the main server' \
	wait_for 10 follower_answer_is e2e-rewrite.example 192.0.2.55
check_not 'the DNS of the follower does not use the disabled rewrite' \
	follower_answer_is e2e-rewrite-off.example 192.0.2.56

check 'follower gets the clients' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/clients '[.clients[]? | .name] | sort == ["E2E TV", "E2E Tablet"]'
check 'follower gets the settings of a client' api_has "$fol_web" "$fol_pass" \
	/control/clients '.clients[] | select(.name == "E2E TV") | .blocked_services == ["youtube"] and .ids == ["192.0.2.201"] and .use_global_settings == false'

check 'follower is in sync with the lists, rewrites and clients' \
	wait_for 30 metric_is "$fol_metrics" 'dnshome_sync_in_sync' 1
for section in filter_lists rewrites clients; do
	check "follower has no errors in the section ${section}" \
		metric_is "$fol_metrics" "dnshome_sync_section_errors_total{section=\"${section}\"}" 0
done

# Changes and removals.  The two clients exchange an address, which the server
# refuses when it is done as two updates.
on_main POST /control/filtering/remove_url \
	"{\"url\": \"${list_url}\", \"whitelist\": false}"
on_main POST /control/rewrite/delete \
	'{"domain": "e2e-rewrite.example", "answer": "192.0.2.55"}'
on_main POST /control/clients/delete '{"name": "E2E Tablet"}'
on_main POST /control/clients/update \
	'{"name": "E2E TV", "data": {"name": "E2E TV", "ids": ["192.0.2.202"], "use_global_settings": false, "filtering_enabled": true, "use_global_blocked_services": false, "blocked_services": ["youtube", "tiktok"], "tags": [], "upstreams": []}}'
on_main POST /control/clients/add \
	'{"name": "E2E Tablet", "ids": ["192.0.2.201"], "use_global_settings": true, "use_global_blocked_services": true, "tags": [], "upstreams": []}'

check 'follower removes the blocklist' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/filtering/status "[.filters[] | select(.url == \"${list_url}\")] | length == 0"
check 'follower removes the rewrite' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/rewrite/list 'map(select(.domain == "e2e-rewrite.example")) | length == 0'
check_not 'the DNS of the follower no longer answers with the removed rewrite' \
	follower_answer_is e2e-rewrite.example 192.0.2.55
check 'follower follows clients that exchange an address' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/clients '([.clients[] | select(.name == "E2E TV") | .ids] == [["192.0.2.202"]]) and ([.clients[] | select(.name == "E2E Tablet") | .ids] == [["192.0.2.201"]])'
check 'follower is in sync after the changes and removals' \
	wait_for 30 metric_is "$fol_metrics" 'dnshome_sync_in_sync' 1

# 3c. DNS settings, protection, and the settings of the query log and of the
# statistics.

on_main POST /control/dns_config \
	'{"ratelimit": 0, "upstream_dns": ["https://dns10.quad9.net/dns-query", "https://dns.cloudflare.com/dns-query"], "bootstrap_dns": ["9.9.9.10", "1.1.1.1"], "upstream_mode": "parallel", "cache_size": 8388608, "dnssec_enabled": true, "blocking_mode": "custom_ip", "blocking_ipv4": "192.0.2.99", "blocking_ipv6": "2001:db8::99"}'

check 'follower gets the DNS settings' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/dns_info '.ratelimit == 0 and .upstream_mode == "parallel" and .cache_size == 8388608 and .dnssec_enabled == true and .upstream_dns == ["https://dns10.quad9.net/dns-query", "https://dns.cloudflare.com/dns-query"] and .bootstrap_dns == ["9.9.9.10", "1.1.1.1"]'
check 'follower gets the blocking mode' api_has "$fol_web" "$fol_pass" \
	/control/dns_info '.blocking_mode == "custom_ip" and .blocking_ipv4 == "192.0.2.99" and .blocking_ipv6 == "2001:db8::99"'
check 'the DNS of the follower blocks with the address from the main server' \
	wait_for 10 follower_answer_is e2e-sync-blocked.example 192.0.2.99
check 'the DNS of the follower resolves with the upstream servers from the main server' \
	wait_for 20 follower_resolves example.net

on_main POST /control/dns_config '{"blocking_mode": "default"}'
check 'follower gets the blocking mode back' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/dns_info '.blocking_mode == "default"'

# The rules of the main server block a name that exists.  It shows if the
# protection is on: the DNS gives its real address only during a pause.
check 'the DNS of the follower blocks a name that exists' \
	wait_for 20 follower_blocks iana.org

# pause_end PORT PASSWORD prints the end of the pause of the protection in
# seconds since the epoch.  It fails if the server has no pause.
pause_end() {
	api "$1" "$2" GET /control/dns_info |
		jq -e -r '.protection_disabled_until | sub("\\.[0-9]+"; "") | fromdateiso8601'
}

pause_ends_match() {
	end_main="$(pause_end "$main_web" "$main_pass")" || return 1
	end_fol="$(pause_end "$fol_web" "$fol_pass")" || return 1
	end_diff="$((end_main - end_fol))"
	[ "${end_diff#-}" -le 5 ]
}

on_main POST /control/protection '{"enabled": false, "duration": 600000}'
check 'follower gets the pause of the protection' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/dns_info '.protection_enabled == false and .protection_disabled_until != null'
check 'the pause ends at the same time on both servers' pause_ends_match
check 'the DNS of the follower does not block during the pause' \
	wait_for 20 follower_resolves iana.org

applied_in_pause="$(metric "$fol_metrics" 'dnshome_sync_rounds_total{result="applied"}')"
sleep 12
check 'rounds during the pause apply nothing' \
	metric_is "$fol_metrics" 'dnshome_sync_rounds_total{result="applied"}' "$applied_in_pause"
check 'follower is in sync during the pause' \
	metric_is "$fol_metrics" 'dnshome_sync_in_sync' 1

on_main POST /control/protection '{"enabled": true}'
check 'follower gets the end of the pause' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/dns_info '.protection_enabled == true and .protection_disabled_until == null'
check 'the DNS of the follower blocks again' wait_for 20 follower_blocks iana.org

on_main POST /control/protection '{"enabled": false}'
check 'follower gets the protection off without an end' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/dns_info '.protection_enabled == false and .protection_disabled_until == null'
on_main POST /control/protection '{"enabled": true}'
check 'follower gets the protection on' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/dns_info '.protection_enabled == true'

on_main PUT /control/querylog/config/update \
	'{"enabled": true, "interval": 86400000, "anonymize_client_ip": true, "ignored": ["e2e-ignored.example"], "ignored_enabled": true}'
on_main PUT /control/stats/config/update \
	'{"enabled": true, "interval": 604800000, "ignored": ["e2e-ignored.example"], "ignored_enabled": true}'
check 'follower gets the settings of the query log' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/querylog/config '.enabled == true and .interval == 86400000 and .anonymize_client_ip == true and .ignored == ["e2e-ignored.example"]'
check 'follower gets the settings of the statistics' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/stats/config '.enabled == true and .interval == 604800000 and .ignored == ["e2e-ignored.example"]'

check 'follower is in sync with the DNS settings, protection and log settings' \
	wait_for 30 metric_is "$fol_metrics" 'dnshome_sync_in_sync' 1
for section in dns_settings protection query_log statistics; do
	check "follower has no errors in the section ${section}" \
		metric_is "$fol_metrics" "dnshome_sync_section_errors_total{section=\"${section}\"}" 0
done

# 4. No more rounds change anything.

applied_before="$(metric "$fol_metrics" 'dnshome_sync_rounds_total{result="applied"}')"
unchanged_before="$(metric "$fol_metrics" 'dnshome_sync_rounds_total{result="unchanged"}')"
sleep 12
check 'rounds without a change apply nothing' \
	metric_is "$fol_metrics" 'dnshome_sync_rounds_total{result="applied"}' "$applied_before"
check 'rounds without a change are counted' \
	metric_at_least "$fol_metrics" 'dnshome_sync_rounds_total{result="unchanged"}' "$((unchanged_before + 1))"
check 'main server answered "not changed"' \
	metric_at_least "$main_metrics" 'dnshome_sync_bundle_requests_total{result="not_changed"}' 1

# 5. A change by hand on the follower is put back.

api "$fol_web" "$fol_pass" POST /control/filtering/set_rules '{"rules": []}' >/dev/null
check 'a change by hand on the follower is put back' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/filtering/status '.user_rules == ["||e2e-sync-blocked.example^", "# a comment", "||iana.org^"]'

# 6. What must not be synchronized.

check 'follower keeps its own password' runs "$fol_web" "$fol_pass"
check_not 'the password of the main server does not work on the follower' \
	runs "$fol_web" "$main_pass"
follower_sync_port_answers() {
	docker exec "$fol" wget -q -T 2 -O /dev/null http://127.0.0.1:9618/sync/v1/bundle 2>/dev/null
}
check_not 'a follower does not listen on the sync port' follower_sync_port_answers

# 7. A follower with a wrong token gets nothing.

check 'follower with the wrong token runs' wait_for 30 runs "$bad_web" "$fol_pass"
check 'follower with the wrong token counts failed rounds' \
	wait_for 30 metric_at_least "$bad_metrics" 'dnshome_sync_rounds_total{result="failed"}' 1
check 'follower with the wrong token is not in sync' \
	metric_is "$bad_metrics" 'dnshome_sync_in_sync' 0
check 'follower with the wrong token has no rule of the main server' \
	api_has "$bad_web" "$fol_pass" /control/filtering/status '(.user_rules // []) == []'
check 'main server counted the refused requests' \
	metric_at_least "$main_metrics" 'dnshome_sync_bundle_requests_total{result="refused"}' 1

# 8. The main server is off.

docker stop "$main" >/dev/null
check 'follower sees that the main server is off' \
	wait_for 40 metric_is "$fol_metrics" 'dnshome_sync_in_sync' 0
check 'follower keeps the rules while the main server is off' api_has "$fol_web" "$fol_pass" \
	/control/filtering/status '.user_rules == ["||e2e-sync-blocked.example^", "# a comment", "||iana.org^"]'
check 'the DNS of the follower still blocks while the main server is off' \
	follower_blocks e2e-sync-blocked.example
check 'the DNS of the follower still resolves while the main server is off' \
	follower_resolves example.org

# 9. The main server is back.

docker start "$main" >/dev/null
check 'main server runs again' wait_for 30 runs "$main_web" "$main_pass"
check 'follower gets in sync again by itself' \
	wait_for 40 metric_is "$fol_metrics" 'dnshome_sync_in_sync' 1

echo "passed: ${passed}  failed: ${failed}"

[ "$failed" -eq 0 ]
