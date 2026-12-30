# Early check in real SEB over HTTPS (Windows laptop)

Status: **PROCEDURE READY — real SEB execution still PENDING**. The check page (`apps/candidate-web/seb-check.html`), shared browser probe (`apps/candidate-web/seb-probe.js`), and automated survival tests are implemented; **no real SEB run has been executed in this workspace**.

This is §23 current scope. It must pass on a real Windows laptop with official SEB before pilot features. If SEB cannot meet these requirements, change the runtime; do not weaken the gates. Use **synthetic data and a consenting adult only** — no student volunteers until `docs/privacy/checklist.md` is closed.

## 0. Keep private keys out of the repository

All certificates and keys live outside `C:\HOME\apex`, for example in `$env:USERPROFILE\apex-certs`. Never put `*.key`, `*.pem`, `*.pfx`, `*.p12`, `ca.crt`, `edge.crt`, `edge.csr`, `*.seb` or `*.sqlite` inside `C:\HOME\apex`. `.gitignore` in the repository root also excludes these patterns as a backstop. Delete `$env:USERPROFILE\apex-certs` after the check.

## 1. Prerequisites

- Windows 10/11 laptop with **SEB 3.4+ for Windows (64-bit)** installed from <https://safeexambrowser.org/download_en.html> (3.3.2+ exposes the JS API Config Key fallback; older 3.x works with HTTP header keys).
- Go 1.27+ and `openssl` on PATH (Git for Windows includes `openssl.exe`, or install OpenSSL).
- `SEBConfigTool.exe` from the SEB Start Menu / `C:\Program Files\SafeExamBrowser\`.
- Permission to import a test CA certificate into the Windows certificate store (or to embed the public CA certificate in the `.seb` file).
- For the kill step under kiosk mode: a **second Windows admin machine on the same LAN** (WinRM / PowerShell remoting) or administrator credentials to create a scheduled task before starting SEB. SEB kiosk mode blocks Task Manager, PowerShell and Alt-Tab inside the exam desktop, so the kill must come from outside SEB.

## 2. Storage comparison: localStorage, IndexedDB strict, and the fsync'd file test

| Store | API / commit point | Durability semantics | What the automated test actually proves |
|---|---|---|---|
| `localStorage` (current journal) | Synchronous `setItem()` returns once the value is accepted by the renderer's storage layer. | The spec does **not** require `fsync` to stable media before `setItem` returns; Chromium/CEF writes through a LevelDB-backed store whose disk flush may lag behind the synchronous JS call. A sudden power cut can therefore lose a very recent write even though `setItem` returned. | `apps/candidate-web/test/seb-survival.test.ts` and `test/journal.test.ts` use an **fsync'd Node file** to simulate durable writes. That is stronger than `localStorage` and cannot prove browser-level durability. |
| IndexedDB `durability: 'strict'` | `db.transaction(store, 'readwrite', { durability: 'strict' })`; resolve on **`transaction.oncomplete`**. | IndexedDB 3.0 (MDN `IDBTransaction.durability`): `'strict'` means the user agent "may consider that the transaction has successfully committed only after verifying that all outstanding changes have been successfully written to a persistent storage medium". It is a **hint**, not a JavaScript-exposed `fsync` guarantee. `'relaxed'` commits once written to the OS without subsequent verification; `'default'` uses the bucket's default. | `apps/candidate-web/test/seb-probe.test.ts` uses an in-memory IndexedDB double that records the `durability: 'strict'` option and `tx.durability`; it verifies API usage and survival reporting, **not** real CEF disk flush. Real evidence comes only from the check page running inside SEB during a hard power-off. |
| File-backed `fsync` (simulation only) | `writeSync` + `fsyncSync` in `test/seb-survival.test.ts`; SQLite `WAL` + `synchronous=FULL` on the edge. | Calls the OS to flush to stable storage. Still relies on the disk/controller honouring the flush. | Proves only the simulated OS-level path and the server's SQLite path; it does **not** represent the candidate browser's `localStorage` or IndexedDB implementation. |

**Why the check page tests both:** the journal currently uses `localStorage`, but if a hard power-off shows `localStorage` losing recent writes while IndexedDB `durability: 'strict'` (awaited `oncomplete`) survives at the same delay, migrating the journal to IndexedDB strict is the evidence-backed fix. Both backends receive the **same known snapshot** under the **same key** (`apex.journal.v1.00000000-0000-4000-8000-000000000001`), so their survival is directly comparable.

**Recording the delay between write and interruption:**
- `seb-probe.js` stores `probe_written_at` (UTC ISO timestamp at write completion) inside each record, and `seb-check.html` shows a live "Elapsed since write completion" timer plus the write duration and effective `durability`.
- Choose a deliberate delay (e.g. 1 s, 5 s, 10 s) between clicking **Write known entries** and the interruption, and optionally type the observed seconds into the **Observed delay between Write and interruption** field before clicking **Inspect what survived**.
- `Inspect what survived` reports for each backend: `written_at`, `inspected_at`, `approx_write_to_inspection_ms` (upper bound on write→interruption delay, because it also includes time to reboot and click Inspect), `recorded_delay_ms` (operator-supplied), and the exact surviving `client_token`, `epoch`, `ack_seq`, `operations`, `next_seq`, `pending_seqs`.

## 3. Generate a local HTTPS certificate (outside the repository)

Open PowerShell and set `$certDir` to a folder outside `C:\HOME\apex`. Replace `192.168.1.50` with your laptop's LAN IP if you will open SEB from another machine (find it with `ipconfig`). Using `https://localhost:8443` on the same laptop needs only `DNS:localhost,IP:127.0.0.1`.

```powershell
$certDir = Join-Path $env:USERPROFILE 'apex-certs'
New-Item -ItemType Directory -Force -Path $certDir | Out-Null

openssl req -x509 -newkey rsa:3072 -nodes -sha256 -days 30 `
  -keyout "$certDir\ca.key" -out "$certDir\ca.crt" `
  -subj "/CN=Apex Local Test CA"

openssl req -newkey rsa:3072 -nodes -sha256 `
  -keyout "$certDir\edge.key" -out "$certDir\edge.csr" `
  -subj "/CN=apex-local"

@"
subjectAltName=DNS:localhost,IP:127.0.0.1,IP:192.168.1.50
"@ | Set-Content "$certDir\edge.ext"

openssl x509 -req -in "$certDir\edge.csr" -CA "$certDir\ca.crt" -CAkey "$certDir\ca.key" `
  -CAcreateserial -out "$certDir\edge.crt" -days 30 -sha256 -extfile "$certDir\edge.ext"

# Stub central also serves HTTPS in default non-dev mode (Wave 1 S-04). Give it its
# own certificate signed by the same test CA with localhost + 127.0.0.1 SANs.
openssl req -newkey rsa:3072 -nodes -sha256 `
  -keyout "$certDir\central.key" -out "$certDir\central.csr" `
  -subj "/CN=apex-central-local"

@"
subjectAltName=DNS:localhost,IP:127.0.0.1
"@ | Set-Content "$certDir\central.ext"

openssl x509 -req -in "$certDir\central.csr" -CA "$certDir\ca.crt" -CAkey "$certDir\ca.key" `
  -CAcreateserial -out "$certDir\central.crt" -days 30 -sha256 -extfile "$certDir\central.ext"
```

`ca.key`, `edge.key` and `central.key` are private keys and must never enter the repository (`.gitignore` excludes `*.key` and `*.crt`).

## 4. Trust the certificate in SEB

Pick either method:

- **Windows trust store (simplest on one laptop):** run PowerShell as Administrator:
  ```powershell
  Import-Certificate -FilePath "$env:USERPROFILE\apex-certs\ca.crt" -CertStoreLocation Cert:\LocalMachine\Root
  ```
- **Embed the public CA in the `.seb` profile:** import `ca.crt` (public certificate only) into your user certificate store by double-clicking it, then in `SEBConfigTool.exe` go to **Network → Certificates → Choose TLS/SSL certificate to embed into configuration**, select `Apex Local Test CA`, and save the `.seb` file. Leave **Pin embedded certificates** off unless you intend to pin. SEB then trusts the edge without a certificate warning and no private key is embedded.

A certificate warning in SEB is a **FAIL** — `window.isSecureContext` and camera permission require a trusted chain matching the hostname/SAN.

## 5. Configure SEB (`SEBConfigTool.exe`)

1. **General → Start URL:** `https://localhost:8443/seb-check` (or `https://<laptop-IP>:8443/seb-check`). Set **Allow user to quit SEB** = on and a test quit password so you can perform the clean-close test inside kiosk mode.
2. **Exam → Browser Exam Key / Config Key:** enable **Use Browser Exam Key and Config Key** (`sendBrowserExamKey = true`). This makes SEB send `X-SafeExamBrowser-ConfigKeyHash` on every HTTP request. SEB 3.3.2+ Windows also sets `SafeExamBrowser.security.configKey` in the JS API.
3. **Exam → Session Handling (critical for journal survival):**
   - **Clear browser session when starting an exam or starting SEB** = **OFF**
   - **Clear browser session when ending an exam or terminating SEB** = **OFF**
   (`removeLocalStorage = false`; leaving either ON erases the journal and client token.)
4. **Browser → Browser Security:** **Delete cache when re-configuring or terminating SEB (Win)** = **OFF** (only effective when session clearing is off).
5. **Network → Filter:** allow `https://localhost:8443/seb-probe.js` and `https://localhost:8443/api/v1/seb-check` (or the laptop IP and port) if URL filtering is enabled.
6. **Security → Kiosk Mode:** use the intended kiosk mode (**Create New Desktop** or **Disable Explorer Shell**); do not switch to "None" for the kill/power tests, since they must work under kiosk mode.
7. **Config File → Save Settings:** save as an exam-start `.seb` file outside the repository (e.g. `$env:USERPROFILE\apex-certs\apex-check.seb`). Use "Use SEB settings file for ... starting an exam".
8. **Exam → Config Key:** **last, after saving the final `.seb`**, copy the 64-character Config Key string. Any later settings change invalidates it. Store it in a shell variable `$CONFIG_KEY` for step 6, not in the repository.

### How the edge verifies the Config Key

Real SEB computes `X-SafeExamBrowser-ConfigKeyHash = SHA256(absolute request URL without fragment + Config Key)` (lowercase hex). The SEB 3.3.2+ Windows JS API exposes `SafeExamBrowser.security.configKey` = `SHA256(page URL without fragment + Config Key)`. The page forwards that value in `X-Apex-SEB-Config-Key` **and declares the exact page URL it was calculated from** in `X-Apex-SEB-Page-URL` (`location.href.split('#')[0]`). The edge verifies `X-Apex-SEB-Config-Key` against `ConfigKeyHash(X-Apex-SEB-Page-URL, pinned key)` and requires the declared page URL to be same-origin with the API request. A missing, wrong or URL-mismatched value returns HTTP 403. `backend/tests/durability_test.go::TestJSAPIConfigKeyVerifiedAgainstPageURL` proves this against an independent SHA-256 vector and 9 live request cases.

## 6. Start the stub central and the TLS edge (non-dev, HTTPS + HMAC)

Both binaries default to `DevMode = false` (Wave 1 `S-04`) and **validate config before creating any SQLite DB file**. In non-dev mode:

- **Central** refuses to start without a non-empty `-auth-token`, a loadable `-tls-cert`/`-tls-key` pair, and serves **HTTPS only** (`ListenAndServeTLS`). It enforces bearer + per-device HMAC + active non-revoked `edge_devices` rows on `POST /api/v1/edge/sync`. Pass `-edge-devices` (JSON map `edge_device_id` -> HMAC secret) or `$env:APEX_EDGE_DEVICES` so central loads device secrets via `ConfigureDeviceSecret` at startup (which never clears an existing `revoked_at`).
- **Edge** refuses to start without `-seb-config-key`, a loadable `-tls-cert`/`-tls-key` pair, and named `-staff-credentials` (or `$env:APEX_STAFF_CREDENTIALS`, JSON map `staff_id` -> `{"secret","role","institution_id"}`) containing **at least one `invigilator` and one `operator`** (valid roles only, non-empty IDs/secrets). `-staff-token` is **rejected** in non-dev mode. When `-central-url` is set it must be `https://` and `-edge-device-id` + `-edge-device-secret` must be non-empty. Omitting `-central-url` is allowed (edge runs without central sync — the local `/seb-check` probe still works).

> **Why the commands below use `$env:` for JSON blobs:** Windows PowerShell 5.1 can mangle embedded double quotes when passing JSON literals as native command-line arguments to `go run` / `.exe`. Both binaries read `APEX_STAFF_CREDENTIALS`, `APEX_EDGE_DEVICES` and `APEX_EDGE_DEVICE_SECRET` from the environment directly, which avoids that quoting trap completely.

> **Trust note for edge→central HTTPS:** `seb-check` itself only needs SEB to trust `edge.crt` (§4). For edge's background outbox sender to trust `central.crt` over `https://localhost:8444` too, `ca.crt` must be in the **Windows Root certificate store** of this machine (§4 option 1: `Import-Certificate -FilePath "$env:USERPROFILE\apex-certs\ca.crt" -CertStoreLocation Cert:\LocalMachine\Root`, run as Administrator), because Go's HTTP client uses the OS root pool and never skips certificate verification. If you deliberately do **not** import `ca.crt` into Windows Root (e.g. you used §4 option 2 only), omit `-central-url` / `-edge-device-secret` from the edge command below and start central standalone (or with `-dev` only for a throwaway non-candidate loopback check) so edge does not attempt HTTPS sync to a CA it does not trust. Never disable TLS verification.

Before starting, remove any stale SQLite files from earlier runs if you want a clean database (SQLite WAL/SHM files included):

```powershell
Remove-Item "$env:TEMP\apex-central.sqlite*" -Force -ErrorAction SilentlyContinue
Remove-Item "$env:TEMP\apex-edge.sqlite*" -Force -ErrorAction SilentlyContinue
```

**Terminal 1 — central (non-dev HTTPS on `:8444`):** run from `C:\HOME\apex\backend`:

```powershell
cd C:\HOME\apex\backend
$certDir = Join-Path $env:USERPROFILE 'apex-certs'
$env:APEX_EDGE_DEVICES = '{"edge-check-1":"test-edge-device-secret"}'
# Optional: named staff accounts allowed to read central /inspect with an audit row.
$env:APEX_STAFF_CREDENTIALS = '{"operator-1":{"secret":"test-operator-secret","role":"operator","institution_id":""}}'
go run ./cmd/central -addr :8444 -db "$env:TEMP\apex-central.sqlite" `
  -tls-cert "$certDir\central.crt" -tls-key "$certDir\central.key" `
  -auth-token test-central-token
```

**Terminal 2 — edge (non-dev HTTPS on `:8443`):** run from `C:\HOME\apex\backend`:

```powershell
cd C:\HOME\apex\backend
$certDir = Join-Path $env:USERPROFILE 'apex-certs'
$CONFIG_KEY = '<paste 64-char Config Key from SEB Config Tool>'
# Named staff accounts on edge (no -staff-token allowed in non-dev). JSON via env var:
$env:APEX_STAFF_CREDENTIALS = '{"invigilator-1":{"secret":"test-invigilator-secret","role":"invigilator","institution_id":""},"operator-1":{"secret":"test-operator-secret","role":"operator","institution_id":""}}'
$env:APEX_EDGE_DEVICE_SECRET = 'test-edge-device-secret'
go run ./cmd/edge -addr :8443 -db "$env:TEMP\apex-edge.sqlite" `
  -tls-cert "$certDir\edge.crt" -tls-key "$certDir\edge.key" `
  -seb-config-key $CONFIG_KEY `
  -seb-check-html C:\HOME\apex\apps\candidate-web\seb-check.html `
  -edge-device-id edge-check-1 `
  -central-url https://localhost:8444 -central-token test-central-token
```

Both processes log JSON to stdout through the `logsafe` redacting handler (`error` values are logged only as Go `error_type`, never error message bodies). Expect `central listening` with `tls=true, dev_mode=false` and edge listening on `:8443` without a `DEV MODE ENABLED` warning.

The edge serves `/seb-check` and `/seb-probe.js` from the directory of `-seb-check-html`, both under the same Config Key check. Optional PowerShell check of the Config Key hash:

```powershell
$url = 'https://localhost:8443/api/v1/seb-check'
$bytes = [Text.Encoding]::UTF8.GetBytes($url + $CONFIG_KEY)
$hash = -join ([Security.Cryptography.SHA256]::HashData($bytes) | ForEach-Object { $_.ToString('x2') })
```

`/api/v1/seb-check` JSON also returns `expected_config_key_hash` for the exact URL it received. Edge `GET /healthz` is unauthenticated liveness returning `status`, `pending_outbox`, `oldest_unsynced_age_seconds` and `server_time` (all JSON responses carry `Cache-Control: no-store`).

### What `/seb-check` does and does not call (important for interpreting `client_token`)

- `/seb-check` is a **local storage probe**: it writes and inspects a known synthetic snapshot in `localStorage` (key `apex.journal.v1.00000000-0000-4000-8000-000000000001`) and IndexedDB `apex-seb-survival-v1` (`durability: 'strict'`). It does **not** call `authenticate`, `answers`, `submit`, `events` or `GET /sittings/{id}` and needs **no sitting row and no sitting code** provisioned in the edge DB. Its only network call after page load is `GET /api/v1/seb-check` (with the SEB Config Key header or JS API headers) to render the Config Key verification banner.
- The `client_token` field shown in the probe report is a **synthetic probe value** (`44444444-4444-4444-8444-444444444444` from `seb-probe.js`), written only to test whether storage survives restart/power loss. In a real candidate session `DurableJournal` stores the server-issued `device_credential` in that same `snapshot.client_token` field name for storage-format compatibility — that field name is **not** a server credential type by itself.

### If you also exercise the sitting API manually (outside `/seb-check`)

- Candidate calls (`GET /api/v1/sittings/{id}`, `POST .../answers`, `.../submit`, `.../events`) require **both** the SEB Config Key header and header **`X-Device-Credential: <device_credential>`**. `device_credential` comes only from a first successful `POST /api/v1/sittings/authenticate` (`{"sitting_code":"..."}` against a provisioned, unexpired, non-terminal sitting with no active credential yet) or from a new edge HTTP `Transfer` response. Body `client_token` is a required UUID in v1 schemas but is **never** used to authenticate. Code re-entry after issuance returns `403 TRANSFER_REQUIRED`.
- Staff calls use headers `X-Staff-Token: <named account secret>` and `X-Staff-ID: <matching staff_id>`:
  - `POST /api/v1/sittings/{id}/transfer`: `invigilator` role; body `{"transfer_id","sitting_id","staff_id","reason"}` with `staff_id` equal to `X-Staff-ID` and non-blank `reason`. Returns `transfer-response` including `staff_id`, `reason`, non-secret `client_token` UUID ref and one-time `device_credential`.
  - `POST /api/v1/edge/sessions/{id}/close` and `POST /api/v1/edge/sessions/{id}/purge`: `operator` role; body `{"reason":"..."}` (non-blank).
  - `POST /api/v1/edge/sync/now`: `invigilator` **or** `operator` role. On central sync failure returns `502 {"error":"central sync failed"}`.
  - `Finalize` has **no HTTP route** (`/finalize` returns 404).

### CLI flags and non-dev `ValidateConfig` reference (Wave 1)

- `cmd/edge`: `-dev` (or `APEX_DEV_MODE=1`), `-addr` (default `:8080`), `-db`, `-contracts`, `-staff-token` (`APEX_STAFF_TOKEN`, **dev only**), `-staff-credentials` (`APEX_STAFF_CREDENTIALS`), `-central-url` (`APEX_CENTRAL_URL`), `-central-token` (`APEX_CENTRAL_TOKEN`), `-edge-device-id` (default `edge-1`), `-edge-device-secret` (`APEX_EDGE_DEVICE_SECRET`), `-seb-config-key` (`APEX_SEB_CONFIG_KEY`), `-seb-check-html`, `-sync-interval` (default `5s`, `0` disables background sync ticker), `-tls-cert`, `-tls-key`.
- `cmd/central`: `-dev` (or `APEX_DEV_MODE`), `-addr` (default `:8081`), `-db`, `-contracts`, `-auth-token` (`APEX_CENTRAL_TOKEN`), `-tls-cert`, `-tls-key`, `-staff-credentials` (`APEX_STAFF_CREDENTIALS`, used for `/inspect` staff auth), `-edge-devices` (`APEX_EDGE_DEVICES`, JSON map `edge_device_id` -> HMAC secret loaded via `ConfigureDeviceSecret`).
- Non-dev `edge.ValidateConfig` requires: non-blank `SEBConfigKey`; non-blank and loadable `TLSCertPath`/`TLSKeyPath`; `StaffToken == ""`; `StaffCredentials` non-empty IDs/secrets with roles only `invigilator`/`operator` and at least one of each; and if `CentralURL != ""`, `https` scheme with host plus non-blank `EdgeDeviceID` and `EdgeDeviceSecret`. Non-dev `central.ValidateConfig` requires non-blank `AuthToken` and loadable `TLSCertPath`/`TLSKeyPath`.
- **Development fallback (not for this SEB check):** `-dev` / `APEX_DEV_MODE=1` skips non-dev `ValidateConfig` restrictions, permits plain HTTP `CentralURL` and shared `StaffToken`, and permits HMAC-free central sync when central is also in `DevMode` — and logs a loud `DEV MODE ENABLED` warning. If `SEBConfigKey` is set even in `-dev`, edge still verifies it; if `SEBConfigKey` is empty, `verifySEB` allows requests **only** in `DevMode` (never use an empty key for any SEB gate measurement — the Config Key row would say `NOT ENFORCED` and fail the check). Do **not** use `-dev` for the step-7 gate runs above; the non-dev commands in this section are the reference setup.

## 7. Run the check inside SEB

Open `apex-check.seb` (double-click) to start SEB at `https://localhost:8443/seb-check`.

1. Confirm three lines:
   - **HTTPS / trusted certificate: pass**
   - **SEB Config Key verification: pass: Config Key verified against page URL via JS API** (or `request URL via HTTP header` on SEB without JS API; `NOT ENFORCED` means you forgot `-seb-config-key`; fix before continuing)
   - **Camera permission: pass: permission granted, stream discarded without saving frames**
2. Click **Write known entries**. The page writes this exact synthetic snapshot to **both** `localStorage` and IndexedDB (`durability: 'strict'`, database `apex-seb-survival-v1`, store `journal`) under `apex.journal.v1.00000000-0000-4000-8000-000000000001`:
   - `client_token = 44444444-4444-4444-8444-444444444444`
   - `epoch = 1`, `ack_seq = 1`
   - `operations = [1:aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1=SEB-SURVIVAL-Q1, 2:aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2=SEB-SURVIVAL-Q2]`
   - expected `next_seq = 3`, `pending = [2]`
   - Note the `written_at` timestamps and elapsed timer; pick a deliberate delay (e.g. 5 s) before interrupting.
3. For **each** of the three interruptions below, reopen the same `.seb` at the same origin, enter the observed delay, click **Inspect what survived**, and copy the exact output for **both backends** into the record tables.

### 7a. Close SEB (clean quit, inside kiosk)

Use SEB's own configured quit shortcut / Quit button with the test quit password (`allowQuit = true`). This is the only interruption performed from inside kiosk mode; SEB may run session-end handlers, which is why the "clear browser session when ending SEB" setting must be OFF.

### 7b. Kill ALL SEB processes (no SEB shutdown handler, under kiosk mode)

Kiosk mode blocks Task Manager, PowerShell, Cmd and Alt-Tab, so do **not** try to kill from inside the SEB desktop. Use an **out-of-band administrator channel**:

- **Option A — WinRM from a second Windows admin machine on the same LAN** (run *before* starting SEB on the candidate machine: `Enable-PSRemoting -Force` as admin, and ensure the test network profile allows WinRM):
  ```powershell
  # On the second machine; $target = candidate laptop IP/hostname
  $target = '192.168.1.50'
  Invoke-Command -ComputerName $target -Credential (Get-Credential) -ScriptBlock {
    # Covers main app, Chromium/CEF child processes, runtime, service, config/reset helpers.
    Get-CimInstance Win32_Process |
      Where-Object { $_.Name -like 'SafeExamBrowser*' -or $_.Name -like 'Seb*' -or
                     ($_.ExecutablePath -and $_.ExecutablePath -like '*\SafeExamBrowser\*') } |
      ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
    Get-Service | Where-Object { $_.Name -like '*SafeExamBrowser*' -or
                                 $_.DisplayName -like '*Safe Exam Browser*' } |
      Stop-Service -Force -ErrorAction SilentlyContinue
  }
  ```
  Single-command fallback (kills the main executable's whole process tree, plus the SEB service):
  ```powershell
  taskkill /F /T /IM SafeExamBrowser.exe
  sc.exe stop SafeExamBrowserService
  ```
  (Service name varies by SEB version; the `Get-Service` wildcard above covers all of them.)
- **Option B — pre-created Scheduled Task running as SYSTEM** (if WinRM is unavailable): before starting SEB, create a task `ApexKillSEB` with action `powershell -NoProfile -Command "<the Stop-Process block above>"`, "Run with highest privileges", triggered manually. From the second machine run `schtasks /Run /S 192.168.1.50 /TN ApexKillSEB /U <admin> /P <password>`, or use `psexec \\192.168.1.50 -s -h <script.ps1>`.

After all SEB processes are gone, reopen `apex-check.seb` on the candidate laptop and click **Inspect what survived**. No SEB exit/cleanup handler ran.

### 7c. Hard power-off (the real Q1 test, under kiosk mode) — repeat at the shortest delay

**Do not** use Start → Shut down, `shutdown /s`, `Stop-Process`, or closing the lid — those allow Windows and SEB to flush caches and run exit handlers. With SEB running in kiosk mode and the probe entries written:

1. Click **Write known entries** and wait only for the write summary to appear. Cut power **immediately** — the shortest delay you can actually measure (target ≤ 1 s). Note `written_at` and the exact elapsed seconds from write completion to power-off (use the live timer and a phone stopwatch); this is the `recorded_delay_ms` to type into **Inspect what survived** after reboot.
2. Press and **hold the physical power button for 10–15 seconds** until the laptop powers off completely (indicators/fan stop). If the battery is removable and authorized, pulling the battery is an equivalent hard cut.
3. Wait a few seconds, press power to boot Windows, log in, and reopen `apex-check.seb` at the same origin. Enter the observed delay and click **Inspect what survived**; record exact survival for **both** backends.
4. **Repeat at least 6 consecutive hard power-offs at this shortest delay**, rewriting the known entries before each cut. One survival proves little: an intermittent LevelDB/CEF flush lag can pass once and fail the next time. If all 6 pass, do **3 trials at ~2 s and 3 trials at ~5 s** as a minimum sweep. If any trial fails for a backend, record the exact delay and failing fields, mark that backend **FAIL**, and change the runtime/profile or migrate the journal backend before proceeding to pilot features.

This is the only step that tests real hardware disk-flush behavior (Q1, §11/§24).

### Pass criterion and results tables

**Pass for each trial:** `client_token = 44444444-4444-4444-8444-444444444444`, `epoch = 1`, `ack_seq = 1`, operations 1 and 2 with exact values, `next_seq = 3`, `pending_seqs = [2]` — for **both** `localStorage` and `indexedDB-strict`. Any missing or changed field is a **FAIL**; record the delay at which it failed and change the runtime/profile before proceeding to pilot features.

For each interruption, record the **delay between write completion and the cut** (not the total time until inspection) alongside the exact surviving fields for each backend. `approx_write_to_inspection_ms` from the report is an upper bound that includes reboot time; `recorded_delay_ms` is the operator-measured write→interruption delay.

| Interruption | Trial | Delay after write (s) | Backend | client_token | epoch / ack_seq | operations | next_seq / pending | Pass? |
|---|---|---|---|---|---|---|---|---|
| Close SEB | 1 | | localStorage | | | | | |
| Close SEB | 1 | | indexedDB-strict | | | | | |
| Kill all SEB processes | 1 | | localStorage | | | | | |
| Kill all SEB processes | 1 | | indexedDB-strict | | | | | |
| Hard power-off (shortest) | 1 | | localStorage | | | | | |
| Hard power-off (shortest) | 1 | | indexedDB-strict | | | | | |
| Hard power-off (shortest) | 2 | | localStorage | | | | | |
| Hard power-off (shortest) | 2 | | indexedDB-strict | | | | | |
| Hard power-off (shortest) | 3 | | localStorage | | | | | |
| Hard power-off (shortest) | 3 | | indexedDB-strict | | | | | |
| Hard power-off (shortest) | 4 | | localStorage | | | | | |
| Hard power-off (shortest) | 4 | | indexedDB-strict | | | | | |
| Hard power-off (shortest) | 5 | | localStorage | | | | | |
| Hard power-off (shortest) | 5 | | indexedDB-strict | | | | | |
| Hard power-off (shortest) | 6 | | localStorage | | | | | |
| Hard power-off (shortest) | 6 | | indexedDB-strict | | | | | |
| Hard power-off (~2 s) | 7–9 | | localStorage / indexedDB-strict | | | | | |
| Hard power-off (~5 s) | 10–12 | | localStorage / indexedDB-strict | | | | | |

Paste the raw JSON from **Inspect what survived** for every trial (in the table or a dated log such as `docs/testing/seb-results-YYYYMMDD.md`). A backend passes Q1 only if **every** trial at the tested delays passes.

## 8. Which SEB settings erase the journal and device credential

Both `localStorage` and IndexedDB live in the SEB browser profile under **`%LOCALAPPDATA%\SafeExamBrowser\`**, scoped to the exact origin (`scheme://host:port`). They are erased by:

- **Clear browser session when starting an exam or starting SEB** (`removeBrowserProfile` / session clearing),
- **Clear browser session when ending an exam or terminating SEB**,
- **Delete cache when re-configuring or terminating SEB (Win)** when session clearing is enabled,
- `removeLocalStorage = true` in a `.seb` config file,
- deleting `%LOCALAPPDATA%\SafeExamBrowser\` or `%APPDATA%\SafeExamBrowser\`, uninstalling/reinstalling SEB, or changing the origin (host, port or HTTP → HTTPS),
- browser "clear site data" if the user is allowed to reach it.

In the `/seb-check` probe this erases the synthetic probe record (`client_token: 44444444-...`) — that is exactly what the cleared-storage columns report. In a real candidate session, erasing browser storage erases both the journal and the persisted `device_credential`.

**Real edge behavior when a device credential is missing or revoked (Wave 1 `S-01`):**
- Normal resume after an SEB restart uses the **persisted `device_credential` in `X-Device-Credential`** (not by re-entering the sitting code). Re-entering the sitting code after a credential already exists for the active epoch returns `403 TRANSFER_REQUIRED` with no credential.
- A **missing or unknown (never-issued) credential** — e.g. after storage was cleared and the client cannot present its old credential, or after presenting a made-up UUID — gets **HTTP 403 `FORBIDDEN`** on candidate endpoints with **0 rows written and 0 quarantine rows** (not `TRANSFER_REQUIRED`, because the edge cannot distinguish an unknown credential from an attack and never leaks sitting state).
- A **known but revoked / old-epoch credential** for this sitting (i.e. the edge already rotated the credential during a prior transfer, and this old laptop still holds its old credential) gets `403 TRANSFER_REQUIRED` on `SyncState`/`Submit`, HTTP 200 `AnswerAck` `status="TRANSFER_REQUIRED"` with `stale_epoch`/`stale_client` quarantine on `IngestAnswers` for a non-terminal sitting, and `stale_client` quarantine on `IngestEvents` — never applied to committed answers.
- Obtaining a new epoch and a new `device_credential` always requires **invigilator-approved** `POST /api/v1/sittings/{id}/transfer` (`invigilator` `X-Staff-Token` + `X-Staff-ID`, body `staff_id` matching, non-blank `reason`). The server revokes old credentials, bumps `epoch`, keeps `highest_committed_seq`, returns the new `device_credential` once in the HTTP transfer response and syncs the transfer record (`staff_id`/`reason`, no credential) to central.

## 9. Automated coverage already run here

- `apps/candidate-web/test/seb-survival.test.ts` (4 tests, real `fsync`'d file storage): known token + two known entries, exact survival reports for clean reopen, fresh OS process with no graceful shutdown (kill), simulated power loss with RAM discarded, and cleared storage (`TRANSFER_REQUIRED`).
- `apps/candidate-web/test/seb-probe.test.ts` (5 tests, in-memory IDB double): both `localStorage` and IndexedDB `durability: 'strict'` probes, exact survival fields, delay recording, and cleared-backend loss reports.
- `apps/candidate-web/test/journal.test.ts`: local journal reaction to a `TRANSFER_REQUIRED` ack (`applyAck` -> `saveState`), resume numbering, no false `Saved`, camera stream discarded.
- `backend/tests/security_test.go` (16 top-level `TestS01`–`TestS08` suites, synthetic/loopback scope): device credential issuance/rotation/expiry and credential-header auth, S-03 whole-batch 400 tenant/session binding and cross-institution staff denial, fail-closed non-dev config and real binary startup before DB creation, per-device HMAC + `edge_devices` revocation and non-dev TLS sync, named staff roles/`staff_audit` surviving purge, central transfer `staff_id`/`reason` + `invalid_payload` parity (and stripping `device_credential` from quarantine), `logsafe` redaction, safe error bodies, `/healthz` metrics, `no-store` and authenticated/audited `/inspect`. **These prove software behavior only — not Q1 power loss in SEB.**
- `backend/tests/durability_test.go::TestJSAPIConfigKeyVerifiedAgainstPageURL`: independent SHA-256 vector + 9 live cases proving JS API Config Key verification against the declared page URL (including fragment removal, query/path changes, wrong origin, missing page URL, wrong Config Key, and standard header control).
- `backend/tests/durability_test.go::TestSEBCheckPageServesProbeModule`: `/seb-check` and `/seb-probe.js` served and Config Key enforced.
- `backend/tests/durability_test.go::TestConfigKeyAndStaffAuthorization`: real URL-hashed `X-SafeExamBrowser-ConfigKeyHash` (missing/wrong = 403, correct = 200) and JS API fallback.

**Hardware results remain MISSING** until the table in step 7 is filled in on a real SEB installation. A partial real-Chromium check (clean browser close and repeated forced process kills at 0.25–0.8 s; no SEB, no hardware power cut) and the probe/page bugs it exposed and fixed are recorded in `docs/testing/chromium-partial-check.md`.
