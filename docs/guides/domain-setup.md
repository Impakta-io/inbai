Status: current

# Domain setup

This page is the reference for the DNS records inbAI needs, how to check them, deliverability, and the outbound relay. To go from a rented server to a working mail host, follow [Run inbAI on a public host](public-host.md), which links here.

## The records

Two groups of records matter.

| Record | Name | Where it comes from |
| --- | --- | --- |
| `A` | The mail host, such as `mail.agents.example.com` | You create it. It points at the server's public IPv4 address. `inbai doctor` checks that the name resolves. |
| `A` | The API host, such as `api.agents.example.com` | You create it. `inbai init --public` prints it. Caddy needs it to obtain a certificate. |
| `PTR` (reverse DNS) | The server's IP address | Your server provider sets it, to the mail host name. `inbai doctor` checks it. |
| `MX`, `TXT` (SPF, DKIM, DMARC), and the client and certificate records | The domain and names under it | `inbai domain add` prints them. Stalwart computes them. |

`inbai domain add` prints only the last row. The first three depend on your server, so you set them yourself. The mail host name is `mail.<domain>` unless you gave `--hostname` to `inbai init`.

Not every record that `inbai domain add` prints is needed on an inbAI host. `inbai init --public` sorts them:

| Need | Records |
| --- | --- |
| Required | The `A` record of the API host, `MX` at the domain, the SPF `TXT` records at the domain and at the mail host, the DKIM `TXT` records under `_domainkey`, and the DMARC `TXT` record at `_dmarc`. |
| Optional | The TLS report `TXT` record at `_smtp._tls`, and any record not named in this table. |
| Not needed | The `SRV` records for mail clients (`_imaps`, `_pop3s`, `_submissions`, `_caldavs`, `_carddavs`, `_jmap`), the `CNAME` records `autoconfig`, `autodiscover`, `ua-auto-config`, and `mta-sts`, and the `TXT` records at `_mta-sts` and `_ua-auto-config`. Agents use the inbAI API, not a mail client, and MTA-STS needs Stalwart on port 443; see [Ports and MTA-STS](#ports-and-mta-sts). |

`init --public` prints the required records in full with their status, names the optional ones, and counts the rest. With `--json`, each item of `mailDnsRecords` has `"required": true` or `false`.

## Print and check the records

`inbai domain add` reads the zone file Stalwart computed for the domain. Copy those records into the domain's DNS zone, then run the command again. Each record gets one status:

| Status | Meaning |
| --- | --- |
| `published` | This machine sees the record with the expected value. |
| `not published` | This machine does not see the record yet. |
| `mismatch` | A record exists at that name, but its value differs. |
| `lookup failed` | The DNS query itself failed, so the record is unknown. |

The command exits 0 for every status, because the first run happens before the records exist.

```sh
inbai domain add
```

| Flag | Effect |
| --- | --- |
| `--domain` | Selects a domain other than the one stored by `inbai init`. |
| `--config` | Selects the config file. |
| `--tls-insecure` | Skips certificate verification for a host that is not localhost. Localhost skips verification on its own, because the stack uses the certificate Stalwart generates. |

When the server does not have the domain, `inbai domain add` creates it in Stalwart and prints `Created domain <name> in Stalwart.` (`"created": true` with `--json`). It creates only the domain you named.

It then asks the running `inbaid` to put the domain on its list. It exits 1 when `inbaid` does not answer, after it printed the records. How agents get to use the domain is in [More mail domains](public-host.md#more-mail-domains).

The check covers MX and TXT records, which is where SPF, DKIM, and DMARC are published. Reverse DNS, port 25, TLS, and blocklists are checked by [`inbai doctor`](troubleshooting.md#inbai-doctor). `inbai doctor` only reads. For a domain Stalwart does not have, it reports `domain is not configured in Stalwart` with the fix `inbai domain add --domain <name>` and exits 1.

## Deliverability

Publishing the records is necessary for other servers to accept your mail, but it does not guarantee that they do. What `inbai doctor` checks for you:

- SPF, DKIM, and DMARC records are published, as `TXT` lines.
- The server's address has reverse DNS that equals the mail host name.
- The address is not listed on Spamhaus ZEN or SpamCop. If it is, request removal from that list before you send mail. Blocklists are queried for IPv4 addresses only. An IPv6 address is listed as `not checked` and does not fail the run.

`doctor` does not send a message and cannot tell you whether a receiving provider puts your mail in spam. A new server address has no sending history, so start with small volumes of mail that people expect.

## A domain that already has mail

A domain has one set of MX records. If `example.com` already receives mail through a provider such as Google Workspace or Microsoft 365, its MX records point to that provider. Pointing them at inbAI moves all of the domain's mail to inbAI, and the provider stops receiving it.

Give inbAI a subdomain instead, such as `agents.example.com`:

```sh
inbai init --public --domain agents.example.com
inbai domain add
```

On a server that is already set up, skip `init` and run `inbai domain add --domain agents.example.com`.

Every record in the printed zone file sits at or under the subdomain. None of them clash with the provider's records:

| Record | Name | Provider record it leaves alone |
| --- | --- | --- |
| MX | `agents.example.com` | MX on `example.com` |
| SPF | TXT on `agents.example.com` | SPF on `example.com` |
| DKIM | TXT on `<selector>._domainkey.agents.example.com` | DKIM keys under `_domainkey.example.com` |
| DMARC | TXT on `_dmarc.agents.example.com` | DMARC on `example.com`; the subdomain's own record takes precedence for subdomain mail |

Many DNS providers add the zone name to each record name for you. In the `example.com` zone, enter `agents`, not `agents.example.com`. Before you save, check that no new record and no changed record is at `example.com` itself.

Agent addresses then look like `support@agents.example.com`. The subdomain also keeps agent sending reputation apart from the domain people use.

inbAI does not set up addresses on `example.com` itself while another provider receives that domain's mail. That would need routing rules at the provider, the inbAI host in the domain's SPF record, and a separate DKIM selector, and a mistake in any of them affects delivery of the domain's other mail.

## Ports and MTA-STS

The ports are listed in [Run inbAI on a public host](public-host.md#ports). In short, with `inbai init --public`, Stalwart publishes SMTP on port 25 and Caddy serves the API host over HTTPS on port 443, with port 80 for its certificate.

Stalwart's own HTTPS listener stays on `127.0.0.1`. So the client and certificate records in the zone file, such as an MTA-STS policy host, name a host that does not serve them: port 443 there is Caddy, which has no certificate for that name.

A sending server that cannot fetch an MTA-STS policy delivers with opportunistic TLS. The certificate Stalwart generates is not one public clients trust, so such a policy could not be fetched from it either. If you gave Stalwart a trusted certificate, a sender keeps a policy it cached until the policy's `max_age` runs out.

## Outbound mail

With no relay, Stalwart delivers mail for other domains to their MX hosts. `inbai domain relay` replaces that path with one authenticated SMTP server. Mail for a domain this server hosts still stays local.

```sh
export INBAI_OPERATOR_PASSWORD='the-operator-password'
export INBAI_RELAY_PASSWORD='the-relay-password'
inbai domain relay --host smtp.example.net --user mailer --port 587
```

After Docker-mode `inbai init`, the operator password is stored in `config.json`, so you can leave out `INBAI_OPERATOR_PASSWORD`.

`inbai domain relay --off` restores MX delivery. Use a relay when your provider blocks outbound port 25. The relay carries outbound mail only: inbound mail still arrives on port 25 of your server. The command and the passwords are described in [CLI](cli.md#domain-relay). Neither Compose stack runs a relay. Point this command at a relay your provider or you operate.

## Next steps

- [Run inbAI on a public host](public-host.md)
- [More mail domains](public-host.md#more-mail-domains)
- [`inbai doctor`](troubleshooting.md#inbai-doctor)
- [CLI: domain relay](cli.md#domain-relay)
