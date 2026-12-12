# Web interface dependencies

Dependencies are pinned through `package-lock.json`.

## Shipped in the web bundle

| Package | Version | License |
|---|---|---|
| react | 18.3.1 | MIT |
| react-dom | 18.3.1 | MIT |
| scheduler | 0.23.2 | MIT |
| loose-envify | 1.4.0 | MIT |
| js-tokens | 4.0.0 | MIT |
| lucide-react (tree-shaken icons) | 0.460.0 | ISC |
| @fontsource/cinzel | 5.3.1 | OFL-1.1 |
| @fontsource-variable/inter | 5.3.1 | OFL-1.1 |
| @fontsource/jetbrains-mono | 5.3.1 | OFL-1.1 |

The three font copyright notices and SIL OFL texts are retained under
`public/licenses/`.

## Build-time dependencies

The lockfile also pins Vite, the React Vite plugin, TypeScript, esbuild,
rollup, postcss and React type packages. Their lockfile license metadata is
MIT or Apache-2.0. The complete dependency graph is recorded in
`package-lock.json`; see the repository-root `THIRD_PARTY_NOTICES.md` for the
candidate's third-party license inventory.

Bundled artwork and branding rights should be reviewed before redistribution.
