#!/bin/sh

# End-to-end test of the behaviour of a server when one of its two upstream
# servers stops to answer without an error (a "stall").  It starts one server
# of the image under test and two small helper DNS servers as its upstreams,
# all as real containers in a Docker network of their own.  The helpers answer
# each name with a fixed address of their own, so the test needs no internet
# for the lookups and can see which upstream gave an answer.
#
# The test freezes one helper (docker pause): its address still exists, but
# nothing comes back.  This is what a stalled connection to a provider looks
# like to the server.  Then it sends a burst of lookups and measures them.
#
#  1. Upstream mode "load_balance" (the default): the lookups that the server
#     gives to the frozen upstream wait for the upstream timeout.  The test
#     passes this part when it sees that wait.  It is the proof that the test
#     can show the problem.
#  2. Upstream mode "parallel": no lookup waits, whichever upstream is frozen.
#  3. The limit: with both upstreams frozen there is no answer in either mode.
#
# The house servers use encrypted upstreams (DNS-over-HTTPS).  The helpers
# here speak plain DNS.  The part under test is the same: the upstream mode
# decides if one silent upstream delays an answer.
#
# Nothing is kept: the containers have no volumes, the server listens on
# 127.0.0.1 only, and the one-time password is never printed.
#
# Usage:
#
#	sh ./scripts/homelab/e2e-stall.sh homelab/squelch:1.0.3-home.7
#
# Needs: docker, curl, jq, openssl, dig.  Needs internet access once, to
# install the helper DNS program in the helper containers.  The test takes
# about one minute.

set -e -f -u

image="${1:?usage: e2e-stall.sh IMAGE}"
readonly image

id="$$"
net="squelch-e2e-stall-${id}"
srv="squelch-e2e-sserver-${id}"
up1="squelch-e2e-sup1-${id}"
up2="squelch-e2e-sup2-${id}"
readonly id net srv up1 up2

# Addresses in the network of the test.
subnet='10.214.78.0/24'
srv_ip='10.214.78.2'
up1_ip='10.214.78.11'
up2_ip='10.214.78.12'
readonly subnet srv_ip up1_ip up2_ip

# The address that each helper gives for every name.
up1_answer='10.9.9.1'
up2_answer='10.9.9.2'
readonly up1_answer up2_answer

# Host ports.
srv_web=13301
srv_dns=15301
readonly srv_web srv_dns

# Number of lookups in one burst, and the limits in milliseconds.  A lookup
# that waited for a frozen upstream takes about the upstream timeout (10 s).
# A lookup that did not wait takes some milliseconds.
burst_size=12
stall_ms=5000
fast_ms=1000
readonly burst_size stall_ms fast_ms

user='e2e'
srv_pass="$(openssl rand -hex 16)"
readonly user srv_pass

tmp_dir="$(mktemp -d)"
result_file="${tmp_dir}/result"
readonly tmp_dir result_file

passed=0
failed=0

cleanup() {
	docker rm -f "$srv" "$up1" "$up2" >/dev/null 2>&1 || true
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

# api METHOD PATH [JSON] calls the HTTP API of the server and prints the body.
# It fails if the status is not 200.
api() {
	api_method="$1"
	api_path="$2"
	api_body="${3:-}"
	if [ "$api_body" = '' ]; then
		curl -s -f -m 20 -u "${user}:${srv_pass}" -X "$api_method" \
			"http://127.0.0.1:${srv_web}${api_path}"
	else
		curl -s -f -m 20 -u "${user}:${srv_pass}" -X "$api_method" \
			-H 'Content-Type: application/json' -d "$api_body" \
			"http://127.0.0.1:${srv_web}${api_path}"
	fi
}

# api_has PATH JQ_FILTER passes when the response of the GET call makes the jq
# filter true.
api_has() {
	api GET "$1" | jq -e "$2" >/dev/null
}

# on_server METHOD PATH JSON changes a setting on the server.  A refusal is a
# failed check and does not stop the test.
on_server() {
	api "$@" >/dev/null || bad_result "server refused: $1 $2"
}

web_is_up() {
	[ "$(curl -s -m 5 -o /dev/null -w '%{http_code}' "http://127.0.0.1:${srv_web}/install.html")" = '200' ]
}

# setup does the first-run setup of the server.
setup() {
	setup_body="$(jq -c -n --arg u "$user" --arg p "$srv_pass" \
		'{web: {ip: "0.0.0.0", port: 3000}, dns: {ip: "0.0.0.0", port: 53}, username: $u, password: $p}')"
	curl -s -f -m 20 -X POST -H 'Content-Type: application/json' -d "$setup_body" \
		"http://127.0.0.1:${srv_web}/control/install/configure" >/dev/null
}

runs() {
	api_has /control/status '.running == true'
}

# start_helper NAME ADDRESS ANSWER starts a helper DNS server that gives ANSWER
# for every name.
start_helper() {
	docker run -d --name "$1" --network "$net" --ip "$2" --entrypoint sh "$image" -c \
		"apk add --no-cache dnsmasq >/dev/null 2>&1 && exec dnsmasq -k --no-resolv --no-hosts --port=53 --address=/#/$3" \
		>/dev/null
}

# helper_answers ADDRESS ANSWER passes when the helper at ADDRESS gives ANSWER.
helper_answers() {
	docker run --rm --network "$net" --entrypoint nslookup "$image" \
		-type=a ready.stall.test "$1" 2>/dev/null | grep -F -q "$2"
}

# lookup NAME asks the server for NAME and prints "MILLISECONDS ADDRESS".  It
# prints "-1 none" if no answer came, and "MILLISECONDS none" if the answer
# has no address.
lookup() {
	dig +time=25 +tries=1 +noall +answer +stats -p "$srv_dns" @127.0.0.1 "$1" A 2>/dev/null |
		awk '
			$4 == "A" { addr = $5 }
			/Query time:/ { ms = $4 }
			END { print (ms == "" ? -1 : ms), (addr == "" ? "none" : addr) }
		'
}

# server_answers passes when the server gives an address of a helper.
server_answers() {
	lookup "ready-$$-$(date +%s).stall.test" | grep -E -q ' 10\.9\.9\.[12]$'
}

# burst TAG sends the lookups of one burst at the same time, each for a name
# that was never asked before, and writes one line per lookup to the result
# file.
burst() {
	: >"$result_file"
	burst_n=0
	while [ "$burst_n" -lt "$burst_size" ]; do
		burst_n=$((burst_n + 1))
		lookup "q${burst_n}-$1-${id}.stall.test" >>"$result_file" &
	done
	wait
}

# answered prints the number of lookups of the last burst that got an address.
answered() {
	awk '$2 != "none" { n++ } END { print n + 0 }' "$result_file"
}

# slowest prints the time of the slowest lookup of the last burst.
slowest() {
	awk 'BEGIN { m = -1 } $1 > m { m = $1 } END { print m }' "$result_file"
}

# from_helper ANSWER prints the number of lookups of the last burst that have
# the address of that helper.
from_helper() {
	awk -v a="$1" '$2 == a { n++ } END { print n + 0 }' "$result_file"
}

all_answered() {
	[ "$(answered)" -eq "$burst_size" ]
}

none_answered() {
	[ "$(answered)" -eq 0 ]
}

has_stall() {
	[ "$(slowest)" -ge "$stall_ms" ]
}

all_fast() {
	[ "$(slowest)" -ge 0 ] && [ "$(slowest)" -lt "$fast_ms" ]
}

# all_from ANSWER passes when each lookup of the last burst has the address of
# that helper.
all_from() {
	[ "$(from_helper "$1")" -eq "$burst_size" ]
}

# info TEXT prints the numbers of the last burst.
info() {
	echo "INFO  $1: answered $(answered) of ${burst_size}, slowest $(slowest) ms," \
		"from upstream 1: $(from_helper "$up1_answer"), from upstream 2: $(from_helper "$up2_answer")," \
		"over ${stall_ms} ms: $(awk -v s="$stall_ms" '$1 >= s { n++ } END { print n + 0 }' "$result_file")"
}

# set_mode MODE sets the upstream mode and checks that the server has it.
#
# The request also has the list of upstreams, as a request of the dashboard
# has.  A request with the mode alone is saved and shown, but the running DNS
# service keeps the old mode until its next restart: the server restarts the
# service only for some fields, and the mode is not one of them.
set_mode() {
	on_server POST /control/dns_config \
		"{\"upstream_dns\": [\"${up1_ip}\", \"${up2_ip}\"], \"upstream_mode\": \"$1\"}"
	check "upstream mode is $1" api_has /control/dns_info ".upstream_mode == \"$1\""
	check "server answers in mode $1" wait_for 20 server_answers
}

echo "image: ${image}"

docker network create --subnet "$subnet" "$net" >/dev/null

start_helper "$up1" "$up1_ip" "$up1_answer"
start_helper "$up2" "$up2_ip" "$up2_answer"

docker run -d --name "$srv" --network "$net" --ip "$srv_ip" \
	-p "127.0.0.1:${srv_web}:3000/tcp" \
	-p "127.0.0.1:${srv_dns}:53/udp" \
	"$image" >/dev/null

# 1. Setup.

check 'upstream 1 answers' wait_for 90 helper_answers "$up1_ip" "$up1_answer"
check 'upstream 2 answers' wait_for 90 helper_answers "$up2_ip" "$up2_answer"
check 'server starts' wait_for 30 web_is_up

setup
check 'server runs after setup' wait_for 30 runs

on_server POST /control/dns_config \
	"{\"upstream_dns\": [\"${up1_ip}\", \"${up2_ip}\"], \"upstream_mode\": \"load_balance\", \"ratelimit\": 0}"
check 'server has the two test upstreams' api_has /control/dns_info \
	".upstream_dns == [\"${up1_ip}\", \"${up2_ip}\"]"
check 'upstream timeout is the default of 10 seconds' api_has /control/dns_info '.upstream_timeout == 10'

# 2. Mode "load_balance": one silent upstream delays lookups.

set_mode load_balance

burst lb-healthy
info 'load_balance, both upstreams healthy'
check 'load_balance, healthy: all lookups answered' all_answered
check 'load_balance, healthy: no lookup waits' all_fast

docker pause "$up1" >/dev/null
burst lb-frozen
info 'load_balance, upstream 1 frozen'
check 'load_balance, one upstream frozen: all lookups answered in the end' all_answered
check 'load_balance, one upstream frozen: lookups wait for the timeout (the problem shows)' has_stall
check 'load_balance, one upstream frozen: the answers come from the other upstream' all_from "$up2_answer"
docker unpause "$up1" >/dev/null

# 3. Mode "parallel": one silent upstream delays nothing.

set_mode parallel

burst par-healthy
info 'parallel, both upstreams healthy'
check 'parallel, healthy: all lookups answered' all_answered
check 'parallel, healthy: no lookup waits' all_fast

docker pause "$up1" >/dev/null
burst par-frozen-1
info 'parallel, upstream 1 frozen'
check 'parallel, upstream 1 frozen: all lookups answered' all_answered
check 'parallel, upstream 1 frozen: no lookup waits' all_fast
check 'parallel, upstream 1 frozen: the answers come from upstream 2' all_from "$up2_answer"
docker unpause "$up1" >/dev/null

docker pause "$up2" >/dev/null
burst par-frozen-2
info 'parallel, upstream 2 frozen'
check 'parallel, upstream 2 frozen: all lookups answered' all_answered
check 'parallel, upstream 2 frozen: no lookup waits' all_fast
check 'parallel, upstream 2 frozen: the answers come from upstream 1' all_from "$up1_answer"

# 4. The limit: both upstreams silent.  No mode can help.

docker pause "$up1" >/dev/null
burst par-frozen-both
info 'parallel, both upstreams frozen'
check 'parallel, both upstreams frozen: no lookup gets an address (the limit)' none_answered

docker unpause "$up1" "$up2" >/dev/null
check 'server answers again when the upstreams are back' wait_for 30 server_answers
burst par-back
info 'parallel, both upstreams back'
check 'parallel, upstreams back: all lookups answered' all_answered
check 'parallel, upstreams back: no lookup waits' all_fast

echo "passed: ${passed}  failed: ${failed}"

[ "$failed" -eq 0 ]
