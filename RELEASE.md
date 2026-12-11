# Release checklist

This is an unpublished source candidate. The package name and GitHub repository
URL are proposed. npm returning 404 for a public read does not establish that
the name can be registered or that the maintainer owns the @acexy npm scope.

## Local and CI checks

Requires a real Go 1.26 toolchain and Node.js 20+. Run from the source root:

    go mod tidy               # review and commit go.mod + go.sum once generated
    go mod verify
    go fmt ./...
    go vet ./...
    go test ./...
    node scripts/pack.mjs
    node scripts/smoke-npx.mjs --real

`pack.mjs` stages one wrapper, four OS/architecture-specific packages, and
their tarballs under dist. It does not publish. The wrapper has only its bin
entrypoint and exact same-version optional dependencies. The OS packages own
the executable, declare os and cpu, and have no postinstall script. Build
outputs target macOS arm64/x64 and Linux arm64/x64; Node runs the launcher,
and the actual command does not require Go on end-user machines.

`node scripts/smoke-npx.mjs` tests distribution with a harmless test double
from a temporary local registry. It is not evidence that MySQL, the Go SDK,
an executable artifact for another platform, or a proxy is working. The
`--real` form instead checks the real executable for the current platform.
A build should pass on native macOS arm64 and Linux x64 at minimum.

Before first publication, also check in a disposable MySQL 8 test environment:
- use minimally privileged accounts and verify denied changes and writes;
- run the compatibility corpus against mysql and through MCP: backtick identifiers,
  comments, quoted semicolons and backslashes, Unicode, JSON, CTEs, and EXPLAIN;
- exercises separately for direct, SOCKS5, HTTP CONNECT, SSH and proxy then SSH;
- fail closed on a wrong MySQL hostname, bad CA, bad SSH host key, missing secret
  and an unreachable proxy. Verify cancellation, bounded outputs, and no fallback;
- instantiate using a real MCP client's stdio and verify initialize and tools/list,
  one actual read, and clean exit. No unrelated output may appear on stdout.

## Publish only after explicit approval and tests

1. Verify the publishing identity has rights to the **npm** scope; a GitHub
   username does not confer rights to the same npm namespace.
2. Inspect the five exact tarballs with `npm publish --dry-run <tarball> --access public`.
   Review checked-in file lists and checksum the artifacts. Do not publish the
   launcher-only build or any fixture tarball.
3. Publish the four native packages first, then the main wrapper using
   `npm publish <tarball> --access public` on each artifact. Use interactive
   npm approval where required; never add credentials to the source.
4. From a clean environment run the real public command:
   `npx -y @acexy/mysql-mcp@0.1.0 --version`. On a test profile, verify MCP startup.
5. To automate subsequent publishing, configure each package's npm Trusted
   Publisher for the exact GitHub workflow and use an approval-protected release
   environment. The included CI does not publish and needs no registry credentials.

Documentation: https://docs.npmjs.com/creating-and-publishing-scoped-public-packages/
and https://docs.npmjs.com/trusted-publishers/
