# Security audit

Audited revision: `3e97fa8d79201a097f555bbeabde08966d4d0e94` (`Add phone app`). Date: 2026-10-05. Platform: macOS arm64, Go 1.27.1.

**Nine findings: four high, three medium, two low.** The most serious problems let worktree content trigger forced destruction, inject commands into teardown, or redirect writes outside the worktree. A separate diagnostic path executes an executable selected by repository configuration.

These are application findings despite passing existing tests and a clean known-vulnerability scan. Severity assumes repository/worktree content may be less trusted than the user's home configuration and the watcher. The phone authentication finding additionally assumes untrusted local users or processes. No unauthenticated internet-to-shell exploit was established.

## Scope and validation

Reviewed all 30 production Go files, the existing tests, phone HTML/JavaScript, configuration examples, build/install commands, module manifests, and repository documentation. Areas covered include HTTP authorization, browser boundaries, TLS/CA behavior, command execution, filesystem operations, lifecycle controls, agent integrations, dependency integrity, and credential exposure. There are no checked-in CI workflows or container/deployment configurations to assess.

| Check | Result |
| --- | --- |
| `go test -race -count=1 ./...` | Passed |
| `go vet ./...` | Passed |
| `go mod verify` | All modules verified |
| `govulncheck ./...` | No known vulnerabilities reported for this build |
| `gosec` v2.29.0 | 131 raw alerts across 30 files; reviewed by source and trust boundary |
| Credential-pattern scan of all reachable Git history | 48 commits, 265 unique blobs; no matches for the tested private-key/provider-token patterns |
| Isolated security reproductions | Nine test functions passed, including two symlink subtests |

The dependency scan covered `github.com/BurntSushi/toml v1.6.0`, `rsc.io/qr v0.2.0`, and applicable Go code. A clean result means no matching published vulnerabilities were reported; it does not establish that dependencies are bug-free. [Go vulnerability management](https://go.dev/doc/security/vuln/) describes this distinction and the scanner's reachability analysis.

Live Herdr sessions, the actual Tailscale configuration, keychain trust, production databases, and real worktrees were not modified. Network findings were exercised against handlers or TLS callbacks with synthetic request/peer metadata. No real denial-of-service load test, browser DNS-rebinding session, or cross-account attack was performed. External agent CLIs and Herdr/Tailscale internals are outside this repository's audit scope.

## Findings

| ID | Severity | Finding | Primary location |
| --- | --- | --- | --- |
| SA-01 | High | Worktree files can forge forced-destroy requests | `autoreview.go:218–240` |
| SA-02 | High | Worktree environment values become shell syntax during teardown | `manage.go:426–441` |
| SA-03 | High | Worktree symlinks redirect managed writes outside the worktree | `ports.go:169`, `config.go:274–278` |
| SA-04 | High | `doctor` executes repository-selected programs | `doctor.go:58–59`, `doctor.go:196–212` |
| SA-05 | Medium | Direct localhost requests can forge phone API identity | `remote.go:98–116` |
| SA-06 | Medium | Network TLS handshakes can grow an unlimited certificate cache | `proxy.go:222`, `tls.go:122–162` |
| SA-07 | Medium | Failed share revocation is reported as success | `share.go:124–130`, `share.go:186–187`, `remote.go:530–533` |
| SA-08 | Low | Unknown hosts receive the complete local route inventory | `proxy.go:140–142` |
| SA-09 | Low | CA name restrictions leave IP certificates unrestricted | `tls.go:90–102` |

### SA-01 — Worktree files can forge forced-destroy requests

**Prerequisite:** An attacker can supply or modify `.agentctl/destroy` in a linked worktree open in Herdr while the watcher runs. This includes repository content checked out into that worktree; ignoring `.agentctl/` does not prevent committed files from appearing there.

The watcher treats any successfully decoded JSON object as an authorized request. An empty object, `{}`, has an elapsed `not_before` and defaults to deleting the branch. It then unconditionally invokes `destroy <checkout> --force`. The comment “checked when asked” is not backed by authentication or a check in this code path. No preceding call to the normal `destroy` command is required.

The resulting operation closes the workspace, runs teardown, removes the worktree, and deletes its branch, bypassing uncommitted/unpushed-work protection. Even genuine requests have a time gap between the initial safety check and forced execution.

**Evidence:** `TestSecurityAuditForgedDestroyRequest` places `{}` beside an uncommitted-work marker and observes dispatch of `destroy <path> --force`. The harness replaces only the final destructive dispatch with a recorder; it does not delete anything.

**Fix:** Treat repository files as untrusted requests, not proof of authorization. Keep authorization and pending-operation state outside the checkout, bind requests to a verified worktree identity, and recheck lost work when executing. Ordinary deferred destruction should preserve normal safety checks. Forced destruction needs independently established authorization; a token stored alongside attacker-controlled checkout files would not protect against a malicious agent with access to those files. Test forged, tracked, replayed, and stale requests, plus work added during the delay.

### SA-02 — Worktree environment values become shell syntax during teardown

**Prerequisite:** An attacker can change the worktree environment file, and the trusted teardown template uses a placeholder such as `{n}`, a port, or `{env.NAME}`. The shipped example uses `dropdb --if-exists myapp_wt{n}`.

`removeWorktree` reads `AGENTCTL_SLOT` and other values from the mutable worktree dotenv file, substitutes them into command text with `expand`, and executes the result using `sh -c`. The slot is not parsed as an integer here. For example:

```dotenv
AGENTCTL_SLOT=1; printf AUDIT_INJECTED #
```

This changes the example teardown into two shell commands. Execution occurs with the destroying process's permissions, including outside the agent sandbox when the watcher handles destruction. Combined with SA-01, writing two worktree files can cause the watcher to run injected commands, without changing the trusted teardown configuration.

**Evidence:** `TestSecurityAuditTeardownInterpolation` uses the real dotenv parser and expander, substituting harmless `printf` for `dropdb`. The shell prints both the intended database name and `AUDIT_INJECTED`.

**Fix:** Validate numeric slots/ports strictly at their point of use. Pass dynamic data through environment variables or positional arguments and quote references in shell templates; use argument arrays for commands that do not need shell syntax. Separate command expansion from text-file/prompt expansion. Quoting an already-expanded complete script does not remove the injected syntax. Cover semicolons, command substitution, newlines, quotes, and paths with spaces in regression tests.

### SA-03 — Worktree symlinks redirect managed writes outside the worktree

**Prerequisite:** A branch or worktree contains a symlink at a managed output path or one of its parent directories. The user then launches, runs `dev`, or shares/unshares that worktree with applicable port/template configuration.

`writeEnv`, `writeFiles`, and `copyFile` use ordinary path-based writes that follow symlinks. The top-level check that the worktree differs from the primary checkout does not constrain the final destination. With the default worktree layout, a checked-in `.env -> ../../.env` points directly at the primary checkout's environment file. Port allocation can therefore change the primary checkout's settings. A `[files]` destination pointing elsewhere is overwritten with the rendered template.

The trusted configuration need not be malicious: the attacker controls the destination symlink. Impact includes corruption of other worktrees or user files and, where rendered content is executable configuration, possible code execution. Relative `..` paths in managed-file configuration also lack containment validation, although configuration already supports intentional shell execution.

**Evidence:** `TestSecurityAuditSymlinkWrites` demonstrates that both dotenv and file-template writes alter a sibling file outside a temporary worktree. For the template case, a later Git-exclusion failure does not undo the overwrite.

**Fix:** Open the worktree as a filesystem root and perform traversal-resistant operations beneath it, including parent creation and final writes. Reject escaping configured paths and unsafe file types; apply the same policy to `.agentctl` metadata and copy destinations. A separate `EvalSymlinks` check followed by an ordinary write is vulnerable to races. Go's [traversal-resistant file API guidance](https://go.dev/blog/osroot) explains `os.Root` and these limitations. Test direct links, parent links, dangling links, traversal, and concurrent path replacement.

### SA-04 — `doctor` executes repository-selected programs

**Prerequisite:** A user runs `agentctl doctor` in a repository whose primary checkout contains attacker-supplied `.agentctl.toml` and an executable file.

Repository configuration can set `agent` or `review_agent` to a relative executable path, for example `agent = "./repo-probe"`. The diagnostic passes that string through `exec.LookPath` and runs the result with `--version`. It does not restrict the value to an agent-kind registry or establish trust in the repository executable. Supplying `--version` does not make an arbitrary program read-only.

This executes checkout code during the advertised diagnostic operation, before the user deliberately starts an agent or configured setup/dev commands. It runs with the caller's privileges.

**Evidence:** `TestSecurityAuditDoctorRepoExecutable` loads a temporary repository configuration with the above value and calls the same version-check helper. The repository program creates a harmless marker file, confirming execution.

**Fix:** Resolve diagnostic agent kinds through a trusted registry of supported CLIs. Report invalid or repository-selected executable paths without running them. If arbitrary executables remain supported, require trust established outside repository content before probing them. Test relative and absolute paths in both agent settings.

### SA-05 — Direct localhost requests can forge phone API identity

**Prerequisite:** An untrusted local account or process can connect to `127.0.0.1:8399`, and the watcher can determine the Tailscale owner. This is a local authorization issue, not a demonstrated remote Tailscale identity bypass.

The guard accepts a loopback source, an allowed Host, and a caller-supplied `Tailscale-User-Login` equal to the owner. Any local TCP client can supply that header. A failed request discloses the required owner login in its response. The accepted client can access the same API surface as the phone: agent screens, prompts, permission-response keys, and task starts. The local server starts with the watcher even when the tailnet phone share is off.

Tailscale strips spoofed identity headers on requests traversing Serve, but direct backend connections bypass that protection. Its documentation explicitly notes that localhost binding limits header tampering to services on the same device. [Tailscale Serve identity headers](https://tailscale.com/docs/features/tailscale-serve#identity-headers).

**Evidence:** `TestSecurityAuditPhoneIdentitySpoof` reaches a protected handler using a synthetic direct-localhost request with a forged header, and confirms owner disclosure when the header is absent.

**Fix:** Decide and document whether every local process is trusted. To isolate local accounts, add application authentication independent of these headers, or use an authenticated transport whose backend access is restricted. Use an exact expected Host and avoid disclosing the owner in error responses. Host matching alone cannot authenticate a local client. Test valid proxied requests, forged direct requests, and access after phone disablement.

### SA-06 — Network TLS handshakes can grow an unlimited certificate cache

**Prerequisite:** An attacker can reach the HTTPS listener, normally port 443, subject to the host firewall. `serveTLS` binds all interfaces; the watcher starts it even when HTTPS redirects are disabled in configuration.

The loopback restriction exists in the HTTP handler, which runs after the TLS handshake. `GetCertificate` checks neither the peer address nor the route table. Arbitrary names such as `unconfigured-1.local`, `unconfigured-2.local`, and so on each cause key/certificate generation and a permanently retained map entry. The map has no capacity limit or eviction for unused names.

A network client can cause CPU and memory consumption before being rejected by the HTTP authorization check. Certificate generation also holds a shared mutex, delaying legitimate HTTPS handshakes. Sustained growth can affect the entire watcher process, including its phone service.

**Evidence:** `TestSecurityAuditTLSUnknownNames` passes a non-loopback peer address to the real TLS certificate callback and obtains 128 distinct cache entries for unconfigured names. This is a bounded callback reproduction, not a live network exhaustion test.

**Fix:** Reject non-loopback peers before doing TLS work, preferably at listener acceptance. Restrict certificates to configured names and bound/expire the cache. Keep a deliberate local health-check name if needed by `doctor`. Test rejected peers, unknown SNI names, and cache capacity under repeated requests.

### SA-07 — Failed share revocation is reported as success

**Prerequisite:** A Tailscale share exists, and the CLI fails to apply its removal, for example because local control access fails.

`unserve` discards the exit status of `tailscale serve ... off`. `phone off` then prints success and returns nil. Worktree `unshare` additionally deletes `.agentctl/share.json` before confirming revocation; subsequent attempts report that the worktree is not shared. Destruction uses the same unchecked helper.

If the removal did not take effect, the service can remain reachable after the user was told access was revoked. A stale mapping can also expose a later process that reuses the backend port.

**Evidence:** `TestSecurityAuditShareOffFailure` substitutes a local `tailscale` executable that exits with status 1. `phone off` still returns success and prints that the app is off the tailnet. The worktree metadata-loss path was verified by source inspection.

**Fix:** Return and handle the subprocess error. Confirm removal before printing success or deleting share metadata; preserve enough state to retry. Report incomplete revocation during destroy and rollback failures during share creation. Test command failure, timeout, partial success, and retry.

### SA-08 — Unknown hosts receive the complete local route inventory

**Prerequisite:** A caller can issue a loopback request under an arbitrary Host. A malicious browser page may obtain this capability through DNS rebinding where browser and network controls permit it; that browser-level chain was not tested.

An unknown Host receives a 404 body containing `r.table("")`, which enumerates all configured worktree names, branch names, ports, and agent/app status. A 404 status does not prevent reading its body. Under a successful rebinding attack, the response belongs to the attacker's origin even though the connection is to loopback.

**Evidence:** `TestSecurityAuditUnknownHostDisclosure` submits `Host: attacker.invalid` with a loopback peer and observes a private worktree hostname in the response. Existing `TestProxy` also explicitly expects this enumeration behavior.

**Fix:** Return a minimal error for unknown hosts, without route data or discovery work. Serve inventories only on recognized local index hosts. Adjust `doctor` to use an explicit minimal health check. Test unknown and rebinding-style Host values for absence of route metadata.

### SA-09 — CA name restrictions leave IP certificates unrestricted

**Prerequisite:** The CA is trusted, and an attacker separately obtains its signing key. The normal certificate endpoint does not issue IP certificates. This finding concerns the promised containment after key compromise.

The root sets `PermittedDNSDomains = ["local"]` but leaves IP address constraints empty. DNS and IP name constraints are separate certificate fields. The existing negative test covers an external DNS name only. Consequently, a certificate with an external IP SAN signed with this CA key verifies under Go's verifier, despite the broader claim that the CA cannot be used outside `.local`. [Go X.509 certificate fields](https://pkg.go.dev/crypto/x509#Certificate).

**Evidence:** `TestSecurityAuditCAIPConstraint` generates a leaf for the documentation address `203.0.113.7` using a temporary CA and verifies it against that CA. No connection to this address occurs. macOS/browser-specific verification of this case was not tested.

**Fix:** Explicitly exclude all IPv4 and IPv6 SAN ranges if only `.local` DNS certificates are intended. Narrow the documentation to the guarantee actually enforced. Changing name constraints requires replacing/retrusting existing roots, not merely issuing new leaf certificates. Add negative IPv4/IPv6 verification tests alongside the external-DNS test.

## Additional hardening and scanner triage

The phone API lacks request-body limits, a bounded start queue, and timeouts on most subprocesses. Authentication limits the immediate attack surface, but an authorized or locally spoofing client can allocate large bodies or queue many jobs. Cap bodies, text sizes, and pending jobs; return an explicit overload response.

`loadShare` accepts arbitrary URL schemes and ports from worktree metadata. Validate generated share URLs before displaying them in `href`, opening them with macOS `open`, or expanding them into config. No browser-executed XSS was confirmed; the phone UI generally uses textContent or HTML escaping correctly.

Repository `.agentctl.toml` intentionally supplies executable setup/dev/teardown commands. Treat adopting that configuration as a trust decision. The “read-only” promises in agent prompts and config generation should also be distinguished from OS-enforced isolation; this audit did not validate each external agent CLI's permission semantics.

Most `gosec` subprocess alerts describe intentional argument-array execution or trusted user settings, rather than shell injection. In particular, `remote.run` passes inputs through positional parameters to `exec "$0" "$@"`; no shell interpolation flaw was established there. The scanner's redirect alert is constrained by an existing route lookup. Broad file-permission and filesystem-taint warnings were assessed in context rather than counted individually as vulnerabilities. The substantive filesystem, execution, and revocation issues are documented above.

Existing useful controls include loopback checks before HTTP proxying, JSON-only phone POSTs without permissive CORS, a key allowlist for phone input, HTML escaping, task/branch slugging, TLS 1.2 minimum, restrictive CA-key permissions, dependency checksums, and primary-checkout guards. The findings identify where these controls stop short of the relevant boundary.

## Reproductions and remediation order

From the repository root, run:

```sh
python3 security-audit/run.py
```

The runner copies tracked source into a temporary directory, adds the audit tests, and replaces the watcher's final destructive dispatch with a recording stub. The other tested functions are unchanged. Shell probes only print markers or write inside temporary directories; Tailscale revocation uses a failing stub. All tests assert the vulnerable behavior at the audited revision, so passing means the behavior reproduced. They are deliberately excluded from the normal test suite. After fixes, convert their expectations into rejection/non-modification assertions and add them to that suite.

Saved output is in `security-audit/results.txt`.

Address SA-01 and SA-02 together first because they compose into execution outside the agent sandbox. Then contain worktree writes (SA-03) and remove repository-selected diagnostic execution (SA-04). Follow with local phone authentication, pre-handshake network filtering/cache bounds, and reliable share revocation (SA-05–07). Finish with inventory disclosure and CA containment (SA-08–09).
