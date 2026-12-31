# P2-6: what visitor counts cannot tell, and a notice about spikes

From the audit of 2026-12-18 (V-1): the key of a website is public, and the collector believes the address a request says it comes from.
So anybody can send made-up visits with a program, up to the limits.

## The notice

If one network sends a website many visits, the *Visitors* page says so for 7 days. It can be a test, an office or a school, or somebody
sending false visits: StreamScale cannot tell which. All visits are counted as before; nothing is left out.

| A spike is | |
|---|---|
| Many | at least 300 visits within an hour (`COLLECTOR_SPIKE_VISITS`, chart: `workloads.collector.spikeVisits`; 0: never) |
| Most | and at least half of all visits of the website in that time |
| One network | the 256 neighbours of an IPv4 address (/24), or an IPv6 /48 |

300 and one half are a judgement, not a measurement: there was no real traffic to derive them from.

## How it works

1. The collector counts visits by website and network, in memory. After an hour, or after 50,000 networks, it starts again.
2. A visit that is part of a spike gets the mark `spike` in Kafka: yes or no, never which network.
3. The processor writes the time to `sites.visits_spike_at` (migration 0025), at most every 10 minutes. The visit itself is
   stored without the mark.
4. The API returns `visits_spike_at` with the website (1.20.0). Deleting the statistics deletes it too.

For operators: `streamscale_collector_visits_spike_total` counts marked visits of all websites. If every busy website has a
spike, look at `COLLECTOR_TRUSTED_PROXIES`: without it, all visitors behind a proxy seem to come from one address.

## The limits of the counts

They are in the [guide for website owners](guides/visitor-tracking.md#how-exact-the-numbers-are).

## Checks

- `go test ./collector/...`: what is a spike and what is not, the memory limit, and that a marked visit is accepted.
- `make test-e2e`: the notice reaches only the website concerned, and the visits are stored.
- `make test-extraction-e2e`: a real browser's visits, from the collector to the API, with the database roles of production.

## Limits

- Visits from many networks at once (a botnet, rented addresses) are no spike.
- Each copy of the collector counts for itself, and a restart starts the count again. With several copies, a spike needs more visits.
- A mobile network can put many customers behind one address. A website that most of them visit at the same time gets the notice too.
- Forging itself is not prevented. The audit suggests signed codes per page for paying customers; that is not built.
