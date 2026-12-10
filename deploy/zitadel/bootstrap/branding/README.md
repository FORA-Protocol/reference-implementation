# Sign-in branding assets

The logo, icon and font of the two Zitadel instances' sign-in pages and emails.
The developer instance serves MCP developers; the publisher instance serves the
publisher console. The setup (`branding.sh`) uploads these files; nothing is set by hand.

| File | Used for | Source | Git blob | Licence |
|---|---|---|---|---|
| `fora-lockup-small-on-dark.svg` | both instances: the dark-mode logo, which the always-dark publisher pages show at the top left | the FORA brand kit, see below | `e63bbac6ad79e2dcbd6d70161b0718152f8097db` | the FORA name and logo, see below |
| `fora-lockup-small-on-dark.png` | publisher instance: the logo of its emails, whose background is dark | the FORA brand kit | `2ace207504f2972406ea31514bebe2b90e2edbbd` | the FORA name and logo |
| `fora-lockup-small-on-light.png` | developer instance: the logo of its always-light pages and of its emails | the FORA brand kit | `7ac7d6c9e6e4ef04db825dcca5c8bca4c233b3c2` | the FORA name and logo |
| `fora-mark-small-512.png` | both instances: the browser icon, in light and dark mode | the FORA brand kit | `1e6edbac2823969ae97341d12232376a27981c53` | the FORA name and logo |
| `instrument-sans.ttf` | both instances: font of the sign-in pages and emails | Instrument Sans, see below | `3589b81b22d3defc725dfdcdf16b5da7c9adc691` | SIL Open Font License 1.1 (`OFL.txt`) |
| `OFL.txt` | the font's licence, shipped with it | same commit as the font | `26bd2f954bfa282d235370728095db97d8a36f6f` | |

Zitadel accepts each file up to 512 KB. The git blob is what `git hash-object`
prints for the file, so a copy can be checked against its source.
`internal/guards/brand_assets_guard_test.go` checks each blob against its file, that
no file here goes unlisted, and that the files the publisher console also serves
(`instrument-sans.ttf`, `OFL.txt` and `fora-lockup-small-on-dark.svg`) stay
identical to its copies.

## The FORA brand files

The four brand files are `website/public/brand/<file>` of
[FORA-Protocol/protocol](https://github.com/FORA-Protocol/protocol) at commit
`0f13983ea1bcf44b4496f5400b8307e97e350553`, copied unmodified. They are the brand
kit published at <https://fora-protocol.org/brand/>.

The FORA name and logo are not covered by this repository's Apache-2.0 licence. How
they may be used is set out at <https://fora-protocol.org/brand/#using-the-name-and-logo>.

Every email takes its instance's light logo, and mail clients such as Gmail do not
display SVG images, so each light logo is a PNG. The email template shows it 180
pixels wide with its height following the image, so the lockup keeps its proportions.
Only the dark logo is the SVG, which the always-dark publisher pages show. The
developer instance gets the same dark logo, though its pages are always light and
never show it.

To refresh a file, from a checkout of the protocol repository:

```sh
git -C <protocol checkout> show <commit>:website/public/brand/<file> > <file>
```

## The font

`instrument-sans.ttf` is `ofl/instrumentsans/InstrumentSans[wdth,wght].ttf` of
[google/fonts](https://github.com/google/fonts) at commit
`2fc9491da70cf3e1bafd3c3da49244c5a496e9d5`, unmodified. It is the variable font, so
one file covers every weight the pages use. `OFL.txt` comes from the same directory
and commit; the licence names no Reserved Font Name.

The file is renamed because `curl -F file=@…` reads a comma in a file name as a
separator between two files.
