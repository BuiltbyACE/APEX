# Early check in real SEB over HTTPS (Windows laptop)

Status: **PROCEDURE READY — real SEB execution still PENDING**. The check page (`apps/candidate-web/seb-check.html`) and automated survival tests (`apps/candidate-web/test/seb-survival.test.ts`) are implemented; no real SEB run has been executed in this workspace.

This is §23 current scope. It must pass on a real Windows laptop with official SEB before pilot features. If SEB cannot meet these requirements, change the runtime; do not weaken the gates. Use **synthetic data and a consenting adult only** — no student volunteers until `docs/privacy/checklist.md` is closed.

## 0. Keep private keys out of the repository

All certificates and keys live outside `C:\HOME\apex`, for example in `$env:USERPROFILE\apex-certs`. Never put `*.key`, `*.pem`, `*.pfx`, `*.p12`, `ca.crt`, `edge.crt`, `edge.csr`, `*.seb` or `*.sqlite` inside `C:\HOME\apex`. `.gitignore` in the repository root also excludes these patterns as a backstop. Delete `$env:USERPROFILE\apex-certs` after the check.

## 1. Prerequisites

- Windows 10/11 laptop with **SEB 3.4+ for Windows (64-bit)** installed from <https://safeexambrowser.org/download_en.html> (3.4+ exposes the JS API Config Key fallback; older 3.x works with HTTP header keys).
- Go 1.27+ and `openssl` on PATH (Git for Windows includes `openssl.exe`, or install OpenSSL).
- `SEBConfigTool.exe` from the SEB Start Menu / `C:\Program Files\SafeExamBrowser\`.
- Permission to import a test CA certificate into the Windows certificate store (or to embed the public CA certificate in the `.seb` file).

## 2. Generate a local HTTPS certificate (outside the repository)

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
```

`ca.key` and `edge.key` are private keys and must never enter the repository.

## 3. Trust the certificate in SEB

Pick either method:

- **Windows trust store (simplest on one laptop):** run PowerShell as Administrator:
  ```powershell
  Import-Certificate -FilePath "$env:USERPROFILE\apex-certs\ca.crt" -CertStoreLocation Cert:\LocalMachine\Root
  ```
- **Embed the public CA in the `.seb` profile:** import `ca.crt` (public certificate only) into your user certificate store by double-clicking it, then in `SEBConfigTool.exe` go to **Network → Certificates → Choose TLS/SSL certificate to embed into configuration**, select `Apex Local Test CA`, and save the `.seb` file. Leave **Pin embedded certificates** off unless you intend to pin. SEB then trusts the edge without a certificate warning and no private key is embedded.

A certificate warning in SEB is a **FAIL** — `window.isSecureContext` and camera permission require a trusted chain matching the hostname/SAN.

## 4. Configure SEB (`SEBConfigTool.exe`)

1. **General → Start URL:** `https://localhost:8443/seb-check` (or `https://<laptop-IP>:8443/seb-check`). Set **Allow user to quit SEB** = on and a test quit password so you can perform the close/kill tests.
2. **Exam → Browser Exam Key / Config Key:** enable **Use Browser Exam Key and Config Key** (`sendBrowserExamKey = true`). This makes SEB send `X-SafeExamBrowser-ConfigKeyHash` on every HTTP request.
3. **Exam → Session Handling (critical for journal survival):**
   - **Clear browser session when starting an exam or starting SEB** = **OFF**
   - **Clear browser session when ending an exam or terminating SEB** = **OFF**
   (`removeLocalStorage = false`; leaving either ON erases the journal and client token.)
4. **Browser → Browser Security:** **Delete cache when re-configuring or terminating SEB (Win)** = **OFF** (only effective when session clearing is off).
5. **Network → Filter:** allow `https://localhost:8443` (or the laptop IP and port) if URL filtering is enabled.
6. **Config File → Save Settings:** save as an exam-start `.seb` file outside the repository (e.g. `$env:USERPROFILE\apex-certs\apex-check.seb`). Use "Use SEB settings file for ... starting an exam".
7. **Exam → Config Key:** **last, after saving the final `.seb`**, copy the 64-character Config Key string. Any later settings change invalidates it. Store it in a shell variable `$CONFIG_KEY` for step 5, not in the repository.

Real SEB computes `X-SafeExamBrowser-ConfigKeyHash = SHA256(absolute request URL without fragment + Config Key)` (lowercase hex). The edge checks exactly that value with a constant-time compare, plus the SEB 3.4+ JS API value `SafeExamBrowser.security.configKey` forwarded as `X-Apex-SEB-Config-Key`. A missing or wrong value returns HTTP 403.

## 5. Start the stub central and the TLS edge

Run from `C:\HOME\apex\backend` in two PowerShell terminals:

```powershell
go run ./cmd/central -auth-token test-central-token -db "$env:TEMP\apex-central.sqlite"
```

```powershell
$certDir = Join-Path $env:USERPROFILE 'apex-certs'
$CONFIG_KEY = '<paste 64-char Config Key from SEB Config Tool>'
go run ./cmd/edge -addr :8443 -db "$env:TEMP\apex-edge.sqlite" `
  -tls-cert "$certDir\edge.crt" -tls-key "$certDir\edge.key" `
  -seb-config-key $CONFIG_KEY `
  -seb-check-html C:\HOME\apex\apps\candidate-web\seb-check.html `
  -staff-token test-staff-token `
  -central-url http://127.0.0.1:8081 -central-token test-central-token
```

Optional curl-style verification of the Config Key hash from PowerShell:

```powershell
$url = 'https://localhost:8443/api/v1/seb-check'
$bytes = [Text.Encoding]::UTF8.GetBytes($url + $CONFIG_KEY)
$hash = -join ([Security.Cryptography.SHA256]::HashData($bytes) | ForEach-Object { $_.ToString('x2') })
# Send header: X-SafeExamBrowser-ConfigKeyHash: $hash
```

The edge's `/api/v1/seb-check` JSON also returns `expected_config_key_hash` for the exact URL it received.

## 6. Run the check inside SEB

Open `apex-check.seb` (double-click) to start SEB at `https://localhost:8443/seb-check`.

1. Confirm three lines:
   - **HTTPS / trusted certificate: pass**
   - **SEB Config Key verification: pass: X-SafeExamBrowser-ConfigKeyHash matches pinned Config Key** (`NOT ENFORCED` means you forgot `-seb-config-key`; fix before continuing)
   - **Camera permission: pass: permission granted, stream discarded without saving frames**
2. Click **Write known entries**. The page writes this exact synthetic snapshot to `localStorage` under `apex.journal.v1.00000000-0000-4000-8000-000000000001`:
   - `client_token = 44444444-4444-4444-8444-444444444444`
   - `epoch = 1`, `ack_seq = 1`
   - `operations = [1:aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1=SEB-SURVIVAL-Q1, 2:aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2=SEB-SURVIVAL-Q2]`
   - expected `next_seq = 3`, `pending = [2]`
3. For **each** of the three interruptions below, reopen the same `.seb` at the same origin, click **Inspect what survived**, and copy the exact output into the record table:
   - **Close SEB** with its Quit button / Ctrl+Q (clean shutdown).
   - **Kill SEB process**: from another PowerShell terminal run `Stop-Process -Name SafeExamBrowser -Force` (no shutdown handler, no flush).
   - **Cut power**: force shutdown (hold the laptop power button) and reboot; only do this on a machine where it is authorized and safe. This is the only way to verify real hardware disk-flush behavior (Q1).

**Pass criterion for each row:** `client_token` is `44444444-4444-4444-8444-444444444444`, `epoch = 1`, `ack_seq = 1`, operations 1 and 2 with exact values, `next_seq = 3`, `pending_seqs = [2]`. Any missing or changed field is a **FAIL** — change the runtime/profile before proceeding to §23 step 4 or pilot features.

| Interruption | client_token | epoch | ack_seq | operations | next_seq | pending | Pass? |
|---|---|---|---|---|---|---|---|
| Close SEB | | | | | | | |
| Kill SafeExamBrowser.exe | | | | | | | |
| Cut power / force shutdown | | | | | | | |

## 7. Which SEB settings erase the journal and client token

The journal and token are in SEB's browser `localStorage`, key `apex.journal.v1.<sitting_id>`, inside the SEB browser profile under `%LOCALAPPDATA%\SafeExamBrowser\` (CEF user data), scoped to the exact origin (`scheme://host:port`). They are erased by:

- **Clear browser session when starting an exam or starting SEB** (`clearBrowserSessionOnStart` / `removeBrowserProfile` in SEB-JSON),
- **Clear browser session when ending an exam or terminating SEB** (`clearBrowserSessionOnEnd`),
- **Delete cache when re-configuring or terminating SEB (Win)** when session clearing is enabled,
- `removeLocalStorage = true` in a `.seb` config file,
- deleting `%LOCALAPPDATA%\SafeExamBrowser\` or `%APPDATA%\SafeExamBrowser\`, uninstalling/reinstalling SEB, or changing the origin (host, port or HTTP → HTTPS),
- browser "clear site data" if the user is allowed to reach it.

When storage is cleared, the client cannot prove it is the same client: the edge returns `TRANSFER_REQUIRED` and a new epoch + client token require invigilator approval (`POST /api/v1/sittings/{id}/transfer`), with the old client's writes quarantined.

## 8. Automated coverage already run here

- `apps/candidate-web/test/seb-survival.test.ts` (4 tests, real `fsync`'d file storage): writes the same known token and two entries, then reports exactly what survives after (a) clean reopen, (b) a fresh OS process with no graceful shutdown, (c) simulated power loss with RAM discarded, and (d) cleared storage (`TRANSFER_REQUIRED`, no token, no operations). It cannot reproduce SEB's own profile deletion or a real hardware power cut.
- `apps/candidate-web/test/journal.test.ts`: client-token loss, resume numbering, no false `Saved`, camera stream discarded.
- `backend/tests/durability_test.go`: `TestConfigKeyAndStaffAuthorization` verifies the real URL-hashed `X-SafeExamBrowser-ConfigKeyHash` header (missing = 403, wrong = 403, correct = 200) and the JS API fallback header.

**Hardware results remain MISSING** until the table in step 6 is filled in on a real SEB installation.
