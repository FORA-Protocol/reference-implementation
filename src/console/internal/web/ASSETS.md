# Brand files and fonts

The console serves the FORA brand files and two fonts from `static/`. Each one is a
byte-for-byte copy of a file published elsewhere: nothing is redrawn, recoloured,
re-encoded or subset. The tables say where each file comes from. The git blob id is what
`git hash-object` prints for the file, so a copy can be checked against its source.

## Brand files (`static/brand/`)

Source: [FORA-Protocol/protocol](https://github.com/FORA-Protocol/protocol) at commit
`0f13983ea1bcf44b4496f5400b8307e97e350553`, the release of the FORA brand kit
(<https://fora-protocol.org/brand/>).

| File | Used for | Source path | Git blob |
|---|---|---|---|
| `brand/fora-lockup-small-on-dark.svg` | the logo at the top of the sidebar and in the top bar | `website/public/brand/fora-lockup-small-on-dark.svg` | `e63bbac6ad79e2dcbd6d70161b0718152f8097db` |
| `brand/fora-mark-small.svg` | the seal alone, in the collapsed sidebar | `website/public/brand/fora-mark-small.svg` | `82c909e70ee07f7b9c7b4f07d0764386a65d122c` |
| `brand/favicon.svg` | the browser tab icon | `website/public/favicon.svg` | `251f7263e1e3852714568f8fd518c9cb50537f36` |
| `brand/favicon-32.png` | the tab icon for browsers without SVG icons | `website/public/favicon-32.png` | `202c738e55f3b4c9b44566cad6703d9e79e64c6d` |
| `brand/apple-touch-icon.png` | the icon a phone shows for a saved page | `website/public/apple-touch-icon.png` | `adf8c966d4a4575dee86ce98e4b9f9a1464e27f0` |

The FORA name and logo are not covered by this repository's Apache-2.0 licence. How they
may be used is set out at <https://fora-protocol.org/brand/#using-the-name-and-logo>.

To refresh a file, from a checkout of the protocol repository:

```sh
git -C <protocol checkout> show <commit>:<source path> > src/console/internal/web/static/<file>
```

## Fonts (`static/fonts/`)

Source: [google/fonts](https://github.com/google/fonts). Both families are under the SIL
Open Font License 1.1, and each family's `OFL.txt` is served beside its font files.
Neither licence names a Reserved Font Name.

| File | Used for | Source path, commit | Git blob |
|---|---|---|---|
| `fonts/instrument-sans/instrument-sans.ttf` | all text; one variable font covers weights 400 to 700 | `ofl/instrumentsans/InstrumentSans[wdth,wght].ttf` at `2fc9491da70cf3e1bafd3c3da49244c5a496e9d5` | `3589b81b22d3defc725dfdcdf16b5da7c9adc691` |
| `fonts/instrument-sans/OFL.txt` | its licence | `ofl/instrumentsans/OFL.txt`, same commit | `26bd2f954bfa282d235370728095db97d8a36f6f` |
| `fonts/dm-mono/DMMono-Regular.ttf` | code, ids and field names, weight 400 | `ofl/dmmono/DMMono-Regular.ttf` at `bfb7c046dea572dca9fdd435481ba2f36b0a1ebc` | `1cdda9146d31e5dfb28cf299548b73f502142ccc` |
| `fonts/dm-mono/DMMono-Medium.ttf` | the same, weight 500 | `ofl/dmmono/DMMono-Medium.ttf`, same commit | `3e7a7634be5f0c2414f71f459c63c521ce59c5f2` |
| `fonts/dm-mono/OFL.txt` | its licence | `ofl/dmmono/OFL.txt`, same commit | `01450afc0769581ef9548569b1214d88ee28cd1a` |

`instrument-sans.ttf` is renamed from its source, whose name holds a comma and brackets.
The same two Instrument Sans files are in `deploy/zitadel/bootstrap/branding/`, where the
sign-in pages take their font from, and so is `brand/fora-lockup-small-on-dark.svg`.
`internal/guards/brand_assets_guard_test.go` checks every git blob above against its
file, that no file in `static/brand/` or `static/fonts/` goes unlisted, and that the
copies both places carry stay identical.

DM Mono's `OFL.txt` has Windows line endings in its source. `fonts/dm-mono/.gitattributes`
stops git converting them, so the copy stays identical to the source.

To refresh a font file:

```sh
curl -fsSLo src/console/internal/web/static/<file> https://raw.githubusercontent.com/google/fonts/<commit>/<source path>
```
