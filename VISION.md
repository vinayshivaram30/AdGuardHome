# Vision

Squelch keeps the DNS of one house correct, quiet and easy to run, on several
small servers that behave as one.

## Principles

1. **DNS always answers.** A new feature may fail. The DNS service may not. If
   one of our parts cannot start or loses its connection, it logs the error and
   the server continues.
2. **Close to upstream.** AdGuard Home does the hard work. We add only what the
   house needs and upstream does not have. When upstream ships the same thing,
   we remove ours.
3. **Off by default.** With none of our settings, Squelch is AdGuard Home.
4. **Proven in the real thing.** A feature is ready when a test with real
   containers and real DNS requests shows it.
5. **Private.** The servers see what each person in the house looks up. Our
   features show numbers, not names, and need no new access from the internet.
6. **Small.** The simplest solution that one person can maintain wins.

## What does not belong here

- Large changes to upstream's code or web page.
- Features that upstream has announced.
- A copy of the filter lists, or a filter engine of our own.
- Reading the encrypted traffic of the devices in the house.

## Test for a new idea

Which gap did we measure in the house? Can a setting of upstream close it? What
does it cost at each upstream release? If the answers are weak, do not build it.
