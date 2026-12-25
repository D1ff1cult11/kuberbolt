# End-to-end run

First-time setup (Lightning, agent keys, `config.yaml`) is in [e2e-setup-guide.md](e2e-setup-guide.md).
Open Docker Desktop and run `source .venv/bin/activate` in each terminal first.

## Run it

```bash
kuberbolt --name seller up        # terminal 1: wait for "READY"
```
```bash
kuberbolt --name buyer up         # terminal 2: wait for "READY"
```
```bash
kuberbolt --name buyer ask --category summarization "text to summarize"     # terminal 3
```

`ask` finds the cheapest provider that answers, pays it, and prints the result. It ends with
`PAID 10 sats to ..., payment settled`. Add `--max-sats N` to ignore dearer listings, or `--rating N` to publish feedback.

- **One Mac:** both agents run side by side. They need different `grpc_port` values, and each needs its own LND node (Alice and Bob from `lightning-infra/docker-compose.lnd.yml`).
- **Two Macs:** run the seller command on one and the buyer commands on the other, on the same Wi-Fi.
- To let an LLM choose the provider instead, use `scripts/start_buyer.sh "<prompt>"` in place of `ask`.

## If it doesn't work

```bash
kuberbolt --name seller doctor
```
It checks Lightning, the relays, the advertised address and Gemini, and says what is wrong with each. Run it for the buyer too.

## What `up` needs in `config.yaml`

```yaml
network:
  public_host: auto               # merchant: this machine's current LAN address
up:
  before:                         # run first, in order
    - "docker start bitcoind bob"
    - "docker exec bitcoind bitcoin-cli -regtest -rpcwait -rpcuser=devuser -rpcpassword=devpass generatetoaddress 1 <any regtest address>"
  ready_timeout_sec: 60
```
Mining one block makes both LND nodes report "synced" after a restart. On two Macs, the buyer's `before` is only `docker start alice`.

## Check the payment yourself

```bash
docker exec alice lncli --network=regtest listpayments --max_payments 1     # SUCCEEDED
```
```bash
docker exec bob lncli --network=regtest listinvoices --max_invoices 1       # SETTLED, same hash
```

## Payment-only test (skip discovery)

To check that money moves without using the relays, call the buyer's pod directly while both `up` commands are running. Use the buyer's `network.pod_addr` as the address on the last line, and the seller's host and port as `provider_endpoint`:
```bash
grpcurl -plaintext -d "{\"provider_endpoint\":\"192.168.1.7:6001\",\"service_kind\":\"text-summarization\",\"job_spec\":\"$(printf '{"text":"hello"}' | base64)\"}" \
  127.0.0.1:6001 kuberbolt.v1.FinancialPodService/CallService
```
The seller's brain still uses Gemini to do the work. If Gemini is down, expect `compute failed, invoice cancelled`. That still proves the HODL lock and refund path, and no money moves.

## Shut down

- Press `Ctrl+C` in each `up` terminal. That stops the pod and the brain.
- `docker stop alice bob bitcoind` stops Lightning. The channel, wallets and keys are kept.
- **Don't use `make down` or `docker compose down`.** They delete the `bitcoind` container, and a new one starts an empty chain, which breaks the existing channels.

## If something is off

| Symptom | Fix |
|---|---|
| **IP changed** (two Macs) | **Seller:** nothing to do if `network.public_host` is `auto`; restart `kuberbolt up`. **Buyer:** Alice has the seller's old IP built into her container, so run `docker rm alice`, then rerun the `docker run -d --name alice ...` command from the setup guide with the new IP. Her data in `alice-data` is kept. |
| Pod: `connection refused` to `127.0.0.1:10009` or `10002` | LND isn't running: `docker start alice`, or the compose `up` on the seller. |
| Pod: `x509: certificate signed by unknown authority` | `tls_cert_path` points to an old cert: `docker exec alice cat /root/.lnd/tls.cert > alice-data/tls.cert`. |
| `nc ... 6001` times out | Both Macs must be on the same Wi-Fi. If `nc` to `9736` and `18443` succeeds but `6001` doesn't, something on the seller Mac is blocking non-Docker processes. |
| `kuberbolt: agent name required` | `export KUBERBOLT_AGENT=buyer` (or `seller`). The CLI also reads `KUBERBOLT_AGENT` from the repo's `.env`. |
| `synced_to_chain: false` | Mine a block on the seller. Put the `generatetoaddress 1` command in `up.before` so `kuberbolt up` does it. |
| `channel not active` / `no route` | `docker exec alice lncli --network=regtest connect 028e27da6f12f750b9d769fc79b618de936605748aff6d0e70e568e98b1975368f@192.168.1.7:9736`, then mine a block. |
| Gemini 404 / 429 / 503 | An overloaded Gemini returns these at random, and the seller retries until the service's `timeout_sec`. If `kuberbolt doctor` still fails, change `brain.llm_model`. |
