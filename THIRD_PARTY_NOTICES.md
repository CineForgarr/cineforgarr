# Third-party licenses and notices

This candidate includes the following third-party components. The source
license files listed below are retained in the candidate where available.

## Go modules

The Go module's direct and indirect dependencies are pinned in
[`next/go.mod`](next/go.mod) and [`next/go.sum`](next/go.sum). The Go SQLite
driver (`modernc.org/sqlite`) is BSD-3-Clause and publishes a complete
transitive notice inventory for v1.64.0 at
[its upstream third-party license inventory](https://gitlab.com/cznic/sqlite/-/raw/v1.64.0/LICENSE-3RD-PARTY.md).
That inventory covers its bundled SQLite and transitive dependency notices,
including BSD-3-Clause, MIT, Apache-2.0 and public-domain components.
Other Go dependencies are permissively licensed (primarily BSD-3-Clause and
MIT); consult each pinned module's license before redistributing modified
or bundled copies.

## Web dependencies

The web lockfile pins the complete dependency graph. Direct and bundled
licenses include MIT, ISC and SIL Open Font License 1.1; build tooling also
includes Apache-2.0. The bundled fonts retain their complete OFL texts under
[`next/web/public/licenses/`](next/web/public/licenses/). The web-specific
inventory is in [`next/web/LICENSES.md`](next/web/LICENSES.md).

The current npm lockfile contains 119 named package entries with license
metadata: 106 MIT, 6 ISC, 3 OFL-1.1, 2 Apache-2.0, 1 BSD-3-Clause, and 1
CC-BY-4.0. This count is a lockfile metadata inventory, not a substitute for
reviewing upstream notices when packaging or redistributing binaries.

The project is licensed under AGPL-3.0 as stated in `LICENSE`. Unverified
artwork and branding files were excluded from this candidate; restore them
only after their redistribution rights are confirmed.
