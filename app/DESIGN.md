# Design of the Salvo app

The decisions behind the look, so that new screens match the old ones. The code for all of it is in `Sources/Design/`.

## What kind of surface this is

A tool that people operate, and mostly forget. The menu bar panel is the product; the window is for details. So the first rule is calm: a screen says one thing, offers one action, and keeps the rest one click away.

- **One action.** Each screen has one solid indigo button at most: Start, or Open Terminal. In a list, where every row has an action, the button is tinted or quiet.
- **Say it once.** A fact stands in one place. The headline of a machine is the first sentence of its summary, because the numbers next to it say the rest.
- **One gray line.** A row has a name and at most one short line under it. A second sentence goes into the tooltip, or it goes away.
- **Details on demand.** The steps of a start, the output of a sign-in, the checks that passed, older sessions: a small "Show" opens them in place.
- **No empty boxes.** A section without content does not show.

## Ground and sheets

A page is a cool, quiet ground (`canvas`). What belongs together lies on one sheet (`Card`, `CardList`): white on light, dark gray on dark, a hairline around it, 12 points of corner. A sheet never holds a sheet. Rows on a sheet have a hairline between them that begins at the text.

A control on either ground is a veil (`control`), so it is one step darker or lighter wherever it lies. Text has three inks: `ink`, `inkSecondary`, `inkTertiary`. Put `salvoGround()` at the root of every window and sheet. The panel lies on the system's glass, with the same inks.

Distances come from `Space` (4, 8, 12, 16, 24, 32). A page is 660 points wide at most (`DetailPage`), and its parts are 24 apart.

## The mark

A bar and a block above it. The bar is the volume: it stays. The block is the server: an outline when the machine is off, solid when it runs, filling up while it starts, solid with an exclamation mark cut out when it needs you. It is the menu bar glyph (a template image), the state mark of every machine, the hero of the welcome page and the app icon. In the icon one corner of the block comes loose as tiles: compute that appears when you need it and is gone when you do not.

Use the mark for the state of a machine. Do not use a plain colored dot for it anywhere.

The user can give a machine an icon of its own (a click on the mark on the machine's page, or "Choose an Icon…" in its menu). The icon stands in the place of the block, over the same bar, and it tells the state the same way: an outline when the machine is off, solid when it runs, filling up while it starts, a corner cut out with an exclamation mark when it needs you. The icons are system symbols from one list (`MachineIcon.all`). The choice is saved on this Mac, by the machine's name.

## Color

- One accent: indigo, `#4f46e5` on light and `#a5b4fc` on dark, the same as the CLI. It is for the primary action, the current choice, and the single series of a chart. Nothing else. A solid button uses `accentFill`, which is deep enough in the dark for white text.
- State has four colors and nothing else uses them: green runs, amber changes, red needs you, gray is off. As text on a light ground they use the darker steps (`textRunning` and so on) to keep contrast.
- The mark of another product (a coding agent, a tool, a cloud) is the official mark of its maker in its own colors, `BrandMark`. It stands next to the product's name, at 13 to 24 points, and nowhere as decoration. An agent that rests has its mark without color. A product without a mark gets a plain symbol. The files and their sources are in `docs/notes/brand-marks.md`.
- Everything else is neutral.

## Type

SF Pro in six sizes, all in `Theme.swift`: `hero` 28 for the one sentence of a setup screen, `pageTitle` 24 for a name, `figure` 20 for a number that leads, `content` 13, `small` 12 for the second line, `caption` 11. The title of a section is `small`, semibold and gray: it names, it does not shout. Monospaced digits for every number that changes, with a numeric content transition. SF Mono only for things the user types or copies: commands, host names, paths, codes.

## Controls

The app draws its own, in `Controls.swift`; none of them is a stock gray bezel. All have the rounded corner of the mark's block.

| Part | For |
| --- | --- |
| `.salvo(.primary)`, `.tinted`, `.quiet`, `.danger`, `.plain` | Text buttons in three sizes |
| `IconButtonStyle`, `IconMenu` | A symbol that acts, or opens a menu |
| `ValueMenu` | A value that opens a menu to change it |
| `ChoiceBar` | Two to four choices side by side; the lit part slides |
| `SizePicker` | The machine sizes with their prices, in one bar |
| `Chip` | One of many things that are on or off: a tool |
| `salvoField()` | A text field |
| `Row`, `CardList`, `PageSection`, `Fact` | The lines and the parts of a page |
| `Notice` | A message that needs the user |

## The panel

A row per machine: its mark and name, then what happens on it (the agents at work, or when it stops), then what it cost so far with its load. A machine that is off has one line and Start. When something is wrong, red words and their buttons take the place of the gray line. No boxes, and the row keeps its place. The bottom has the month, the window, and a gear with Settings and Quit. There is no power symbol: under a list of machines it would seem to turn them off.

## The sidebar

The app's own rows, on the system's glass. The chosen one is gray, not the accent of the Mac: the marks and prices on it must stay readable. The arrow keys go through the rows.

## The page of a machine

The header has the mark, the name, one sentence and one line of facts, and at the right the one action. Four small pages follow behind a `ChoiceBar`: Overview (cost, stop, load, agents, services), Tools, Sessions, Settings. While the machine starts or stops, only the progress shows. A server of the user's own has no sessions; one that Salvo only watches has no tools. Delete is the last row of the settings and asks in place.

## The setup

Three screens from nothing to a running machine, and no question that has a good answer already.

1. **Connect.** The clouds as rows. A cloud whose login is on this Mac connects with one click; the others ask for a key. The location is the one near the user.
2. **The machine.** What Salvo suggests, as one card with the price, and one button. "Customize" opens name, size, location, idle rule, tools and the two switches of this Mac.
3. **The start.** The mark fills, one sentence says what happens now, and the screen ends in Open Terminal. The open sign-ins stand below as a list: now, later or never.

## Settings

One page in a window that is as tall as the page: a section title, then one card of rows. A row has the name, one control, and a gray line only when the name does not explain itself.

A menu of apps lists the apps that are on this Mac, each with its icon, and Automatic. It does not list apps that are not installed.

## Small pictures

Draw the icon of an app through `SmallIcon`, not with a resizable image. macOS keeps a coarse drawing of each icon for small sizes, and a scaled image takes that one or blurs a large one. `SmallIcon` draws the large artwork down once, for every screen density. Marks in the asset catalog are vector files, so they are sharp at every size.

## The agents of a machine

The panel shows one line for the agents at work: the first one, and a count of the others ("+5"). The pointer on the line shows all of them in a card next to the panel (`HoverCard`), with the path of each one. The card never takes the keyboard, so the panel stays open. The window lists all agents in the page of the machine.

## Services

The overview of a machine lists the watched services, once there is one, as rows: mark, name, what it is, and its state in words. Only a dead service has color. "Watch a Service" in the section's header opens a popover with what the server runs, and the last row is the switch for the alerts. The panel has one line for dead services, with a count, and no line while all is well.

## Adding

A new machine starts at the list that it joins: one plus in the header of the machines, in the panel and in the sidebar, with the same menu (New Machine, Add Existing Server). The File menu and the empty states have the same two commands. No row of text buttons under a list.

## Progress

A start is shown as marks, one per step, that fill from left to right (`StepTicks`), with the current step's sentence from the CLI and a stopwatch. "Show steps" opens the list with details and times (`ProgressBlock`); a start that failed opens it by itself. The phases of the image build stand together under one heading. No log lines unless a step prints them.

## Words

The CLI's words, as they are: machine, server, volume, image, Start, Stop, and the `summary` and `hint` sentences from the JSON. Short sentences, active voice, no exclamation marks. A label that is not a sentence has no full stop. An error shows the CLI's `message` and `hint` in a `Notice`, with the buttons that answer it. Only an error has a red ground; a sign-in that is open is not an alarm.

## Motion

Fast and settled (`Animation.salvo`, 0.28 s). Motion says that state changed: a mark fills, a number rolls, a row grows. The mark of a machine that changes breathes slowly, and so does the menu bar glyph. With Reduce Motion on, nothing loops.

## Keys

In the panel, Up and Down choose a machine (an accent ring marks it), Return presses its primary button, and Escape closes the panel. Tab moves through the single controls as everywhere on the Mac; it clears the chosen row, so Return then belongs to the focused control. Every control has a VoiceOver label that names its machine ("Stop dev").

## Charts

The app draws them itself (`Charts.swift`): a line over a soft area, or bars. One series per chart, so no legend and one hue. No axis and no grid: the number beside the title says how it is now, and the pointer shows the value of any point. Processors and memory are two charts, never two lines in one.

## Speed

Nothing slow runs on the main thread at launch: where the terminals and editors are, and which one the user uses most, comes from a background task (`AppUsage.warmUp`), and so does the state of "Open at login". A clock (`Ticking`) goes around the lines that change, not around a page.
