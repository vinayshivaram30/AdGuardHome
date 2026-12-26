#!/bin/sh

# End-to-end test of the pause for one client of this fork.  It starts a main
# server and a follower as real containers in a Docker network of their own,
# and two short-lived "devices" with fixed addresses in the same network.  One
# device is a persistent client of the servers.  The test pauses that client
# through the control port of the main server and looks at the answers that
# each device gets from each server.
#
# Nothing is kept: the containers have no volumes, they listen on 127.0.0.1
# only, and the one-time passwords and tokens are never printed.
#
# Usage:
#
#	sh ./scripts/homelab/e2e-pause.sh homelab/squelch:1.0.3-home.7
#
# Needs: docker, curl, jq, openssl.  Needs internet access, because the
# servers resolve real names.  The test takes about four minutes: two pauses
# of one minute run to their end.

set -e -f -u

image="${1:?usage: e2e-pause.sh IMAGE}"
readonly image

id="$$"
net="squelch-e2e-pause-${id}"
main="squelch-e2e-pmain-${id}"
fol="squelch-e2e-pfollower-${id}"
readonly id net main fol

# Addresses in the network of the test.
subnet='10.213.77.0/24'
main_ip='10.213.77.2'
fol_ip='10.213.77.3'
tv_ip='10.213.77.10'
other_ip='10.213.77.11'
readonly subnet main_ip fol_ip tv_ip other_ip

# Host ports.
main_web=13201
fol_web=13202
main_metrics=19721
fol_metrics=19722
main_control=19729
readonly main_web fol_web main_metrics fol_metrics main_control

user='e2e'
main_pass="$(openssl rand -hex 16)"
fol_pass="$(openssl rand -hex 16)"
readonly user main_pass fol_pass

tmp_dir="$(mktemp -d)"
sync_token_file="${tmp_dir}/sync-token"
control_token_file="${tmp_dir}/control-token"
page_file="${tmp_dir}/metrics"
readonly tmp_dir sync_token_file control_token_file page_file

openssl rand -hex 32 >"$sync_token_file"
openssl rand -hex 32 >"$control_token_file"
control_token="$(cat "$control_token_file")"
readonly control_token

# A name that exists.  A rule of the test blocks it, so its real address shows
# that the blocking is off.
blocked_name='iana.org'
client_name='E2E TV'
client_path='E2E%20TV'
readonly blocked_name client_name client_path

passed=0
failed=0

cleanup() {
	docker rm -f "$main" "$fol" >/dev/null 2>&1 || true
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

# on_main METHOD PATH JSON changes a setting on the main server.  A refusal is a
# failed check and does not stop the test.
on_main() {
	api "$main_web" "$main_pass" "$@" >/dev/null || bad_result "main server refused: $1 $2"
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

# ask DEVICE_IP SERVER_IP NAME prints the first address that the server gives
# to a device with the address DEVICE_IP for NAME.  The device is a container
# of the image under test that only runs the lookup.
ask() {
	docker run --rm --network "$net" --ip "$1" --entrypoint nslookup "$image" \
		-type=a "$3" "$2" 2>/dev/null |
		awk '/^Name:/ { found = 1 } found && /^Address/ { print $2; exit }'
}

# blocked DEVICE_IP SERVER_IP passes when the server blocks the name of the
# test for the device.
blocked() {
	[ "$(ask "$1" "$2" "$blocked_name")" = '0.0.0.0' ]
}

# not_blocked DEVICE_IP SERVER_IP passes when the device gets a real address.
not_blocked() {
	answer="$(ask "$1" "$2" "$blocked_name")"
	echo "$answer" | grep -E -q '^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$' && [ "$answer" != '0.0.0.0' ]
}

# control METHOD PATH [JSON] sends a control call with the token and prints
# "STATUS BODY".
control() {
	control_method="$1"
	control_path="$2"
	control_body="${3:-}"
	curl -s -m 10 -X "$control_method" -H "Authorization: Bearer ${control_token}" \
		-H 'Content-Type: application/json' ${control_body:+-d "$control_body"} \
		-w '\n%{http_code}' "http://127.0.0.1:${main_control}${control_path}" |
		awk '{ lines[NR] = $0 } END { printf "%s ", lines[NR]; for (i = 1; i < NR; i++) print lines[i] }'
}

# control_status METHOD PATH [JSON] prints the status of a control call.
control_status() {
	control "$@" | cut -d ' ' -f 1
}

# pauses_has JQ_FILTER passes when the list of pauses makes the filter true.
pauses_has() {
	control GET /control/v1/pauses | cut -d ' ' -f 2- | jq -e "$1" >/dev/null
}

echo "image: ${image}"

docker network create --subnet "$subnet" "$net" >/dev/null

docker run -d --name "$main" --network "$net" --ip "$main_ip" \
	-e 'DNSHOME_METRICS_ADDR=0.0.0.0:9617' \
	-e 'DNSHOME_SYNC_ROLE=main' \
	-e 'DNSHOME_SYNC_ADDR=0.0.0.0:9618' \
	-e 'DNSHOME_SYNC_TOKEN_FILE=/run/secrets/sync-token' \
	-e 'DNSHOME_CONTROL_ADDR=0.0.0.0:9619' \
	-e 'DNSHOME_CONTROL_TOKEN_FILE=/run/secrets/control-token' \
	-e 'DNSHOME_CONTROL_STATE_FILE=/opt/adguardhome/work/homelab-pauses.json' \
	-v "${sync_token_file}:/run/secrets/sync-token:ro" \
	-v "${control_token_file}:/run/secrets/control-token:ro" \
	-p "127.0.0.1:${main_web}:3000/tcp" \
	-p "127.0.0.1:${main_metrics}:9617/tcp" \
	-p "127.0.0.1:${main_control}:9619/tcp" \
	"$image" >/dev/null

# The follower also has the settings of the control port.  It must refuse to
# open the port.
docker run -d --name "$fol" --network "$net" --ip "$fol_ip" \
	-e 'DNSHOME_METRICS_ADDR=0.0.0.0:9617' \
	-e 'DNSHOME_SYNC_ROLE=follower' \
	-e "DNSHOME_SYNC_MAIN_URL=http://${main_ip}:9618" \
	-e 'DNSHOME_SYNC_INTERVAL=5s' \
	-e 'DNSHOME_SYNC_TOKEN_FILE=/run/secrets/sync-token' \
	-e 'DNSHOME_CONTROL_ADDR=0.0.0.0:9619' \
	-e 'DNSHOME_CONTROL_TOKEN_FILE=/run/secrets/control-token' \
	-e 'DNSHOME_CONTROL_STATE_FILE=/opt/adguardhome/work/homelab-pauses.json' \
	-v "${sync_token_file}:/run/secrets/sync-token:ro" \
	-v "${control_token_file}:/run/secrets/control-token:ro" \
	-p "127.0.0.1:${fol_web}:3000/tcp" \
	-p "127.0.0.1:${fol_metrics}:9617/tcp" \
	"$image" >/dev/null

# 1. Setup.

check 'main server starts' wait_for 30 web_is_up "$main_web"
check 'follower starts' wait_for 30 web_is_up "$fol_web"

setup "$main_web" "$main_pass"
setup "$fol_web" "$fol_pass"
check 'main server runs after setup' wait_for 30 runs "$main_web" "$main_pass"
check 'follower runs after setup' wait_for 30 runs "$fol_web" "$fol_pass"

on_main POST /control/filtering/set_rules "{\"rules\": [\"||${blocked_name}^\"]}"
on_main POST /control/clients/add \
	"{\"name\": \"${client_name}\", \"ids\": [\"${tv_ip}\"], \"use_global_settings\": true, \"use_global_blocked_services\": true, \"tags\": [], \"upstreams\": []}"

check 'follower gets in sync' wait_for 30 metric_is "$fol_metrics" 'dnshome_sync_in_sync' 1
check 'follower has the client' wait_for 30 api_has "$fol_web" "$fol_pass" \
	/control/clients "[.clients[]? | .name] == [\"${client_name}\"]"

# 2. Before a pause: all devices are blocked on both servers.

check 'main server blocks the name for the client' wait_for 20 blocked "$tv_ip" "$main_ip"
check 'main server blocks the name for another device' blocked "$other_ip" "$main_ip"
check 'follower blocks the name for the client' wait_for 20 blocked "$tv_ip" "$fol_ip"
check 'no pause runs' pauses_has '.pauses == []'
check 'metrics show no pause' metric_is "$main_metrics" 'dnshome_clientpause_active' 0

# 3. Calls that must be refused.

check 'a call without the token is refused' \
	test "$(http_code -X POST -d '{"minutes": 10}' "http://127.0.0.1:${main_control}/control/v1/clients/${client_path}/pause")" = '401'
check 'a call with a wrong token is refused' \
	test "$(http_code -X POST -H 'Authorization: Bearer wrong' -d '{"minutes": 10}' "http://127.0.0.1:${main_control}/control/v1/clients/${client_path}/pause")" = '401'
check 'a pause for a name that no client has is refused' \
	test "$(control_status POST /control/v1/clients/Fridge/pause '{"minutes": 10}')" = '404'
check 'a pause of zero minutes is refused' \
	test "$(control_status POST "/control/v1/clients/${client_path}/pause" '{"minutes": 0}')" = '400'
check 'the refused calls changed nothing' blocked "$tv_ip" "$main_ip"

follower_control_port_answers() {
	docker exec "$fol" sh -c 'netstat -ltn 2>/dev/null | grep -q ":9619 "'
}
check_not 'a follower does not open the control port' follower_control_port_answers

# 4. A pause for the client.

check 'the pause is accepted' \
	test "$(control_status POST "/control/v1/clients/${client_path}/pause" '{"minutes": 10}')" = '200'
check 'main server does not block the client during the pause' \
	wait_for 10 not_blocked "$tv_ip" "$main_ip"
check 'main server still blocks another device' blocked "$other_ip" "$main_ip"
check 'follower does not block the client during the pause' \
	wait_for 30 not_blocked "$tv_ip" "$fol_ip"
check 'follower still blocks another device' blocked "$other_ip" "$fol_ip"
check 'the list shows the pause' \
	pauses_has "(.pauses | length == 1) and .pauses[0].name == \"${client_name}\" and .pauses[0].minutes_left > 8"
check 'metrics show one pause' metric_is "$main_metrics" 'dnshome_clientpause_active' 1
check 'follower is in sync during the pause' \
	wait_for 30 metric_is "$fol_metrics" 'dnshome_sync_in_sync' 1

# 5. The main server restarts during the pause.

docker restart "$main" >/dev/null
check 'main server runs again' wait_for 30 runs "$main_web" "$main_pass"
check 'the pause is still in the list after the restart' \
	pauses_has ".pauses[0].name == \"${client_name}\""
check 'the client is still not blocked after the restart' not_blocked "$tv_ip" "$main_ip"

# 6. The pause is ended by a call.

check 'the end of the pause is accepted' \
	test "$(control_status DELETE "/control/v1/clients/${client_path}/pause")" = '200'
check 'main server blocks the client again' wait_for 10 blocked "$tv_ip" "$main_ip"
check 'follower blocks the client again' wait_for 30 blocked "$tv_ip" "$fol_ip"
check 'the client has its settings from before the pause' api_has "$main_web" "$main_pass" \
	/control/clients '.clients[0].use_global_settings == true and .clients[0].use_global_blocked_services == true'
check 'a second end is refused' \
	test "$(control_status DELETE "/control/v1/clients/${client_path}/pause")" = '404'

# 7. A pause of one minute ends by itself.

check 'a pause of one minute is accepted' \
	test "$(control_status POST "/control/v1/clients/${client_path}/pause" '{"minutes": 1}')" = '200'
check 'the client is not blocked' wait_for 10 not_blocked "$tv_ip" "$main_ip"
sleep 50
check 'main server blocks the client again after one minute' \
	wait_for 30 blocked "$tv_ip" "$main_ip"
check 'follower blocks the client again after one minute' \
	wait_for 30 blocked "$tv_ip" "$fol_ip"
check 'no pause runs after the end' pauses_has '.pauses == []'
check 'metrics counted the end' metric_is "$main_metrics" 'dnshome_clientpause_active' 0

# 8. The main server is off at the end of a pause.

check 'a second pause of one minute is accepted' \
	test "$(control_status POST "/control/v1/clients/${client_path}/pause" '{"minutes": 1}')" = '200'
check 'the client is not blocked before the stop' wait_for 10 not_blocked "$tv_ip" "$main_ip"
docker stop "$main" >/dev/null
sleep 65
docker start "$main" >/dev/null
check 'main server runs after the stop' wait_for 30 runs "$main_web" "$main_pass"
check 'the pause that ended while the server was off is ended at the start' \
	wait_for 30 pauses_has '.pauses == []'
check 'main server blocks the client after the start' wait_for 10 blocked "$tv_ip" "$main_ip"
check 'follower blocks the client after the start' wait_for 40 blocked "$tv_ip" "$fol_ip"
check 'no error when the settings were put back' \
	metric_is "$main_metrics" 'dnshome_clientpause_restore_errors_total' 0

echo "passed: ${passed}  failed: ${failed}"

[ "$failed" -eq 0 ]
