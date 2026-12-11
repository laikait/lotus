# The security test suite

A named set of tests that attack the server the way real attackers do. They work at three levels: raw TCP bytes through a real listener (where a client library would tidy the request up: framing, paths, Host headers), a normal HTTP client against a running server (limits, headers), and direct calls of one component (the file-system resolver, the PHP parameter builder). A new test should say in its comment which attack it models and what must hold. It is one of the 1.0 criteria (row 20 of [the checklist](roadmap/1.0-checklist.md)); an external review is still needed on top of it.

## Run it

```sh
make security                                  # go test -count=1 -run '^TestSecurity' ./...
go test -race -count=1 -run '^TestSecurity' ./...
```

**The rule:** a test is part of the suite when its name starts with `TestSecurity`, in any package. There is no second list to keep up to date. CI runs it on Linux and Windows (job `security`), and the release workflow runs it before it builds a release. The symlink tests skip themselves on a Windows account without the symlink privilege, so the Linux run matters.

Add an attack test with the prefix and it joins the suite. Say in its comment which attack it models and what must hold.

## What it covers

| Attack | Tests (all in `internal/server` unless named) |
|---|---|
| Request smuggling and framing (CL.TE, TE.CL, TE.TE, bare LF, tab in the header) | `TestSecurityConflictingFramingClosesTheConnection`, `TestSecurityUnambiguousPipeliningFollowsTheRFC`, `TestSecurityRequestSmugglingNeverReachesTheProxyBackend` (a backend that does not parse HTTP shows the bytes LOTUS forwards; the hidden request never arrives) |
| Malformed requests, header and body size, slow headers, connection limits | `TestSecurityMalformedRequestsAreRejected`, `TestSecurityOversizedHeadersAreRefused`, `TestSecurityExpectContinueDoesNotInviteAHugeBody`, `TestSecurityDeclaredBodyOverTheLimitIsRefused`, `TestSecuritySlowHeadersAreCutOff`, `TestSecuritySlowHeadersAreCountedAsDropped`, `TestSecurityConnectionLimit`, `TestSecurityProxyBodyLimitBoundary` (99, 100 and 101 bytes against a 100 byte limit, declared and chunked; accepted bodies must arrive whole), `TestSecurityProxyRequestBodyLimit`, `TestSecurityPHPBodyLimit` |
| Path traversal, symlink escape, private files | `TestSecurityTraversalAttempts`, `TestSecurityMissingAndHiddenAndTraversal`, `TestSecuritySymlinkEscapeIsNotServed`, `TestSecuritySymlinkPolicies`, `TestSecurityWindowsHazards` and `TestSecurityOpenRejectsHazardousNamesOnWindows` (`internal/fspath`, `internal/staticfiles`), `TestSecurityPathsCannotLeaveTheWebDirectoryOrReachPrivateFiles` (encoded, double-encoded, backslash and case-varied spellings; each must get one 400, 403 or 404; `.htaccess` and `.htpasswd` stay private even with dotfiles allowed), `TestSecurityHtaccessFilesAreNeverServed`, `TestSecurityHtaccessFilesAreNeverServedButCanBeRead`, `TestSecurityHtaccessCatchAllDoesNotTakeHiddenFilesForPages` |
| httpoxy and forwarded headers | `TestSecurityPHPParamsFromARequest`, `TestSecurityPHPRequestHeaders` (no `HTTP_PROXY`), `TestSecurityPHPIgnoresForwardedForFromUntrustedClients`, `TestSecurityForwardedHeadersAreIgnoredFromUntrustedPeers`, `TestSecurityClientIPFromTrustedProxy` |
| Security audit log (a client forging or hiding lines, a flood crowding out operator records, the wrong address recorded, a link or shared file as the log, secrets written) | `TestSecurityAuditRecordsCannotBeForged`, `TestSecurityAuditFloodKeepsOperatorRecords`, `TestSecurityAuditRejectsUnsafeFile` (Unix), `TestSecurityAuditBasicAuthFailuresAndLockout`, `TestSecurityAuditUsesTrustedClientIdentity`, `TestSecurityAuditProxyProtocolRefusals`, `TestSecurityAuditSignIns`, `TestSecurityAuditChangesAndRefusals`, `TestSecurityAuditAllowListRefusal` |
| Client certificates (mTLS: a connection for one site used for another, trust kept after a reload, forged identity, wrong authority, depth, fingerprint, cached responses) | `TestSecurityMTLSModes`, `TestSecurityMTLSPublicSiteIsNotAsked`, `TestSecurityMTLSHostBypass`, `TestSecurityMTLSReloadChangesOpenConnections`, `TestSecurityMTLSBadTrustBundleKeepsThePolicy`, `TestSecurityMTLSIdentitySpoofing`, `TestSecurityMTLSSkipsTheCache`, `TestSecurityMTLSAuditAndMetrics`, `TestSecurityMTLSBadTrustBundleStopsTheStart`, `TestSecurityMTLSKeyUsageAndExpiryOfReusedResult`, `TestSecurityMTLSLargeBundle`, `TestSecurityMTLSNegotiatesHTTP2`, `TestSecurityMTLSEmptyKeyUsageIsRefused`, `TestSecurityMTLSPinnedCertificate`, `TestSecurityMTLSPinnedCertificateIsNoAuthority`, `TestSecurityMTLSRefusesHTTP3Requests`, `TestSecurityMTLSPinnedCertificateChecks` |
| PROXY protocol (a client claiming an address, a slow or broken header) | `TestSecurityProxyProtocolRejectsUntrustedPeer`, `TestSecurityProxyProtocolRejectsMalformedOrMissingHeader`, `TestSecurityProxyProtocolSlowHeaderDoesNotBlockAccept`, `TestSecurityProxyProtocolPendingLimit`, `TestSecurityProxyProtocolPerIPLimitUsesTheClient`; the parser is fuzzed by `FuzzRead` (`internal/proxyproto`, not part of `make security`) |
| Header injection (CRLF), log injection | `TestSecurityRewriteRejectsHeaderInjection`, `TestSecurityReturnRejectsHeaderInjection`, `TestSecurityAccessLogIsInjectionSafe`, `TestSecurityRedirectCannotLeaveTheSite` (`internal/staticfiles`) |
| Host header attacks | `TestSecurityAbsoluteFormTargetDoesNotConfuseVirtualHosts`, `TestSecurityMisdirectedRequestIsRefused`, `TestSecurityDefaultSiteDecidesWhoAnswersAnUnknownHost`, `TestSecurityUnknownHostNeverReachesABackend` |

## Not covered yet, and known limits of the tests

- **HTTP/2 Rapid Reset and CONTINUATION floods.** The defences are in Go's HTTP/2 implementation; LOTUS has no setting of its own for them, and no LOTUS test sends such a flood. Keep the Go toolchain current (`govulncheck` runs in CI).
- **Slow bodies (slow POST)** against the PHP and proxy paths, and a PHP-FPM-side check of the same framing payloads.
- **Authentication brute force** beyond the existing lock-out tests.
- **`TestSecurityConnectionLimit`** (older test, only renamed here) passes if the limit is one instead of two: it does not check that both allowed connections can serve a request.
- **The reload test does not hold one request in flight across a reload.** Four workers ask all the time, so most reloads overlap with requests, and the test checks that requests were answered around at least nine reloads in ten (the count also includes the checks made between two reloads, so it shows steady load, not an exact overlap with each reload); a request deliberately held across a reload is covered by `TestReloadRemovesAListenerAndLetsRunningRequestsFinish` (a large response that is being read while its listener is removed), and `TestRequestsDuringReloadsAreAlwaysAnswered` runs request loops during swaps; neither is part of this test.
- **The raw TCP backend of the smuggling test** reads a connection until it has been quiet for half a second; a runner that stalls longer than that between two bytes could cut a capture short. The two honest controls run first, so they show that the harness captures whole requests, but they cannot prove that a later attack capture was complete; the idle time is therefore kept well above what a loopback connection needs.
- **The external review** (budget and booking are open) and a fuzzing run of the HTTP/2 and HTTP/3 paths.

## The reload test

`TestReload1000UnderLoad` is separate (not a `TestSecurity` test): 1,000 reloads while clients keep their connections open, with checks on dropped connections, failed requests, goroutines and heap. It runs only when `LOTUS_RELOAD_STRESS=1` is set (`make reload-stress`, CI job `reload-stress`). On the development machine 1,000 reloads take about 5 seconds, with no failed request, and goroutines and heap return to the starting level. The harness's own log buffers must stay out of the heap measurement: the test sends the logs to `io.Discard`.
