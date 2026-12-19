Status: partial — how to run the load tool, and how replicas share the database, are described here. No reference-host measurement is published.

# Scaling

The supported deployment is one Linux host running `inbaid`, PostgreSQL, and Stalwart. This page says how to measure that host and how a second `inbaid` process shares the database. It does not publish a measured result. Run the tool on the host you care about and keep the JSON it prints.

## Measure one run

`inbaid serve` must already be running, and the command below runs from a clone of this repository with Go installed. The tool provisions addresses, sends one extra probe message, then lists and reads.

```sh
# The token inbaid runs with: operatorToken in its config.json,
# or the INBAI_OPERATOR_TOKEN it was started with.
export INBAI_OPERATOR_TOKEN='the-operator-token'
go run ./tools/load -url http://127.0.0.1:8787 -inboxes 10 -messages 1 -concurrency 4
```

### Size a run

`-inboxes` and `-messages` are the size of that run. A count above 50 addresses becomes a job, and the tool waits for it.

The send quotas and per-recipient-domain rate limit still apply, so a large send run stops with HTTP 429 until the operator raises them via these variables:

- `INBAI_QUOTA_INBOX_DAILY`
- `INBAI_QUOTA_DOMAIN_DAILY`
- `INBAI_QUOTA_WORKSPACE_DAILY`
- `INBAI_RATE_RECIPIENT_PER_MINUTE`

The JSON report counts those as errors.

### Read the report

The `events` field has one of three values:

| `events` | When |
| --- | --- |
| `seen` | The probe message appears on `GET /v1/events`. |
| `empty` | The wait ends without one. |
| `unavailable` | The server has no database. |

`eventLagMs` is the time from the probe send returning to seeing that event. A server without a database cannot record one.

> [!NOTE]
> The numbers in the JSON are that run only. This repository does not treat them as a capacity claim.

## More than one inbaid

**Experimental.** This can change or go away between beta versions without an Upgrade line. See [What beta promises](../contributing/releasing.md#what-beta-promises).

### Share one database

Each replica uses the same database, through `INBAI_DATABASE_URL` or `databaseUrl` in its config file. That database holds the signing key, so the replicas verify the same access tokens.

Set `INBAI_SIGNING_KEY` only when every process must use a key you chose, and set the same value on each.

These are in that database, so a replica that restarts can read them:

- The event log
- Cursors
- Webhook deliveries
- The job queue
- The suppression list
- Grants
- Client credentials
- Send quotas
- Idempotency keys
- Bulk jobs

Any replica can claim these, using `FOR UPDATE SKIP LOCKED`:

- Bulk generation
- Cursor sweeps
- Retention sweeps
- The hourly prune
- Webhook deliveries

### Webhook workers

Each replica posts up to `INBAI_WEBHOOK_WORKERS` webhooks at once, 16 unless set, so the total is that number times the replicas. Raise the setting when many receivers are slow and deliveries queue up.

- A worker holds no database connection while it waits on a receiver.
- A claim marks the webhook busy in the database until the POST finishes or 30 seconds pass, so one webhook never has two POSTs in flight, even from two replicas.
- Each worker can hold one open connection to a receiver.

### Prune

The prune keeps the tables from growing without bound. It deletes:

- Events older than `INBAI_EVENT_RETENTION_DAYS` (default 30).
- Finished webhook deliveries older than `INBAI_DELIVERY_RETENTION_DAYS` (default 7).

See [Events](../agents/events.md#retention).

### Stalwart and PostgreSQL

Stalwart stays a single node in this deployment. inbAI does not use a Stalwart Enterprise feature. A second Stalwart node is a later layout, and this project does not ship one.

PostgreSQL can move off the host by changing `INBAI_DATABASE_URL`. Stalwart's messages stay in Stalwart's own database and volume. Copy both before that move, as [backup](backup.md) describes.

## Next steps

- [Backup](backup.md)
- [Events](../agents/events.md)
- [Troubleshooting](troubleshooting.md)
