# Landing page (`site/`)

The page is a static site: `site/index.html`, `site/styles.css`, `site/app.js`. It has no build step and makes no request to another host. It opens from the file system. This note says why it looks the way it does, and what to keep in line when you change it.

## Keep in line

- The page and the README say the same. When you change the install commands, the state of a cloud, a price or a time in one, change it in the other.
- Times are in these places of `index.html`: the caption of the replay ("A start takes about 20 seconds"), the replay itself (12 s, 7 s and 19 s, twice), the section "How it works", step 3 of the setup, and "about 20 seconds" in the two descriptions in the head and in the first paragraph.
- Prices on the page: Hetzner, 8 CPUs and 16 GB, about € 0.095 per hour without tax. Volume of 40 GB, about € 2 a month. No other price is stated as a fact. They are from December 2026.
- The terminal pieces use the words, the layout and the symbols of the real CLI. The replay uses Hetzner names and the price above. The block under "Install" is the unchanged output of `salvo --demo ls`.
- The picture of the menu bar panel is real. `site/img/app-panel-light.png` and `app-panel-dark.png` are copies of `app/Snapshots/panel-light.png` and `panel-dark.png`. They show the demo cloud, and the caption says that its prices are not real. They have 2 pixels per point. When the panel changes, run the test `panel` with `TEST_RUNNER_SNAPSHOT_SCALE=2`, copy the two files, and run the tests again without it. Then set the new `width` and `height` in `index.html`.
- The always-on price in the bill is 730 hours at the hourly price. Hetzner caps the price of a full month, so the page says "uncapped" and "Up to ... less".
- `og:image` is the relative path `og.png`. Social sites need a full address. Change it when the page has a host.

## The idea

Salvo is a meter that runs only while a server exists. The page shows the meter on top of the real terminal: it starts with `salvo up`, counts paid hours through the day, and stands still after the server deleted itself. The page refuses the usual developer tool page: black hero with a glow, a terminal window with three colored dots, three feature cards.

The page looks like the utility meter and the bill. Sofia Sans (a DIN-style face, the type of German meters and standards) for text, with tabular numerals. JetBrains Mono for everything the command line tool prints. Counters with rolling digits. Time tracks with one block per paid hour. Ledger rows with a label on the left and an amount on the right. Hairlines instead of cards. Colors are the CLI's own: indigo `#4f46e5` on light and `#a5b4fc` on dark, green for up, amber for starting, gray for off. One full indigo field holds the bill. No gradients, no glass.

The visitor sees a start in the product's own words, sees that the machine goes away on its own, checks the price with their own hours, and installs it with one line.

The first screen: a header with the mark and section links. Below it the headline "Cloud machines that exist only while they work." at display size on the left, the short explanation and the action "Install Salvo" on the right. Then, across the full width, the stage: the meter strip (state lamp, clock, day track with paid-hour blocks, counters for paid hours and cost), the terminal that plays `salvo up`, and four steps (Start, Work, Idle, Off) that the visitor can press.

The main interaction: the visitor presses a step, the clock runs forward, the counters roll, and after "Off" the clock goes on while the counters stand still. Motion: digits roll like a drum counter, blocks fill from the left, nothing else on the page moves.

## Files

| File | What it is |
| --- | --- |
| `site/index.html` | The page. The replay's four screens are `<template>` elements, `act-1` to `act-4` |
| `site/styles.css` | All styles. The colors are custom properties at the top, light first, dark in a media query |
| `site/app.js` | Three parts: the drum counters, the stage (the replay), the cost calculation |
| `site/fonts/` | Sofia Sans and JetBrains Mono as WOFF2 (latin and latin-ext), with their license texts (SIL Open Font License 1.1) |
| `site/img/` | The two app snapshots |
| `site/favicon.svg`, `favicon-32.png`, `apple-touch-icon.png`, `og.png` | Icons and the social preview image |

Without JavaScript it shows the end of the start, the bill for 8 hours on 22 days, and no step buttons.

## The design system, as built

- **Type.** Sofia Sans, weights 400 to 700, for all text. JetBrains Mono only for what the command line tool prints, for commands, and for clock times and axis labels. Body 18 px (17 px on a phone), terminal 14 px (11 px on a phone). Headlines are weight 700 with tight line height. Numbers are tabular.
- **Color.** Ground `#fafafc`, panel `#ffffff`, ink `#14131f`, two gray steps for less important text, hairlines `#e2e2ec`. Accent `#4f46e5` (dark: `#a5b4fc`). Green `#15803d` (dark `#4ade80`) for "up", amber `#b45309` (dark `#fbbf24`) for "starting", gray for "off". Dark ground `#0d0d15`. The cost section is one full indigo field (`#4f46e5`, dark `#2a268c`) with the bill as a sheet on it. The last section is on ink in both themes.
- **Parts.** The meter strip (lamp, name, state, day track, clock, drum counters). The step row. Terminal blocks with a hairline border and no window buttons. Ledger tables and lists with hairlines between rows. Lanes for the week diagram. No cards, no gradients as decoration, no icons other than the mark and the play button.
- **Motion.** Drum digits roll (0.7 s, ease-out). The clock runs between steps. The fill of the day track and of the month grid follows. With "reduce motion" the page shows the end state of a step at once and plays nothing on its own.
- **Layout.** A 72 rem column with a fluid gutter. Section heads are two columns: the headline on the left, one short paragraph on the right. Three breakpoints: 62 rem, 50 rem, 36 rem.

## Before you change it

- Look at the page at 360, 390, 768 and 1440 px, in light and dark. It must not scroll to the side.
- The stage keeps its height from load through the replay.
