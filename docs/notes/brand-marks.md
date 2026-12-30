# The marks of other products

The app shows the official mark of each product that Salvo recognizes: a coding agent, a tool, a cloud. The marks are in `app/Resources/Assets.xcassets/Brand`, one image set per id of the CLI (`claude`, `tailscale`, `gcp` and so on). `BrandMark` in `app/Sources/Design/Brand.swift` draws them. A product without an image set gets a plain symbol.

All names and marks belong to their owners. Salvo uses a mark only next to the name of its product, to say which product a line is about. It does not say that the owner supports Salvo.

## Where the files come from

| Id | Product | Source | Changes |
| --- | --- | --- | --- |
| `claude` | Claude Code | svgl (`claude-ai-icon.svg`) | none |
| `codex` | Codex | svgl (`codex_light.svg`, `codex_dark.svg`) | fixed size in place of `1em` |
| `opencode` | opencode | svgl (`opencode.svg`, `opencode-dark.svg`) | drawn again without the square ground |
| `github` | GitHub | svgl (`github_light.svg`) | the dark one is the same path in white |
| `tailscale` | Tailscale | drawn from the nine dots of the Tailscale mark | new file |
| `t3` | T3 Code | svgl (`t3-dark.svg`, `t3-light.svg`) | none |
| `rex` | Rex | the icon of the Rex app | made smaller, PNG |
| `herdr` | herdr | herdr.dev (`/live/icons/herdr.png`) | made smaller, PNG |
| `nomac` | NoMac | nomac.app (`/icon.png`) | made smaller, PNG |
| `docker` | Docker | svgl (`docker.svg`) | none |
| `node` | Node.js | Simple Icons (`nodedotjs`) | in the green of Node.js |
| `python` | Python | svgl (`python.svg`) | none |
| `bun` | Bun | svgl (`bun.svg`) | none |
| `go` | Go | svgl (`golang.svg`) | in the blue of Go |
| `rust` | Rust | svgl (`rust.svg`, `rust_dark.svg`) | none |
| `hetzner` | Hetzner Cloud | Simple Icons (`hetzner`) | red square, white letter |
| `azure` | Microsoft Azure | svgl (`azure.svg`) | none |
| `gcp` | Google Cloud | svgl (`google-cloud.svg`) | none |

svgl is https://github.com/pheralb/svgl. Simple Icons is https://simpleicons.org.

## To add a mark

1. Add an image set named after the id that the CLI uses. Use an SVG file. Add a second file for the dark appearance when the mark is black or white.
2. Add the id to `Brand.known`.
3. Run the snapshot test `brandMarks` and look at `app/Snapshots/brand-marks-light.png` and `brand-marks-dark.png`. A mark that the system cannot draw shows as an empty place there.
