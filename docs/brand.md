# Brand guide

How Countermark looks and sounds. Use this for the docs site, slides, social posts, stickers and anything else with the name on it.

![Brand sheet](assets/brand/brand-sheet.png)

## The mark

**The stamped coin.** An ink ring (the coin) with a small green square stamp punched into its edge, holding a white tick.

A countermark is the second stamp punched into a coin to confirm it's genuine. Your agent mints the number. Countermark stamps it.

The stamp is tilted 10 degrees, like a real punch mark. It still reads as a ring and a green square at 16 pixels.

## Files

All in [`docs/assets/brand/`](assets/brand/).

| File | Use it for |
| --- | --- |
| `countermark-logo.svg` / `.png` | Primary lockup: mark plus wordmark, on Paper |
| `countermark-logo-dark.svg` / `.png` | Reversed lockup, on Ink |
| `countermark-mark.svg` | The mark alone, on light backgrounds |
| `countermark-mark-dark.svg` | The mark alone, on dark backgrounds (white ring, lighter green stamp) |
| `countermark-icon.svg` / `countermark-icon-512.png` | App icon, GitHub org avatar, social avatars: reversed mark on an Ink tile |
| `favicon.svg` / `favicon-64.png` | Browser tab |
| `social-card.svg` / `.png` | GitHub social preview (1280 × 640), link previews |
| `brand-sheet.png` | Quick overview of everything above |

The wordmark SVGs set "countermark" as live text in Bricolage Grotesque. Before printing or sending the logo to anyone outside the project, open it with the font installed and convert the text to outlines (Figma, Inkscape or Illustrator) so it looks the same on every machine. The PNGs here were rendered on a machine without Bricolage, so redo them from the outlined SVG before launch.

## Colours

| Name | Hex | Where |
| --- | --- | --- |
| Ink | `#16181D` | Text, the coin ring, dark backgrounds |
| Paper | `#FBFAF7` | Page background, the gap around the stamp |
| Stamp green | `#0B6E4F` | The stamp, pass, buttons and actions |
| Green on dark | `#2FA37A` | The stamp on Ink backgrounds |
| Mint | `#E3F1E9` | Recomputed values, pass backgrounds |
| Wrong red | `#B42318` | Wrong numbers only. Never in the logo. |
| Unclear amber | `#B54708` | Unclear results only. Never in the logo. |
| Muted | `#5F646D` | Secondary text |
| Line | `#E7E4DD` | Borders and dividers |

Green means checked, so it's used for the stamp and for passes, nothing decorative. If everything is green, nothing is.

## Type

- **Bricolage Grotesque** for headlines and the wordmark (Bold 700, letter spacing -0.035em).
- **Inter** for everything you read: body text, labels, docs.
- **JetBrains Mono** for every checked number, score and command.
- The wordmark is always lowercase and all Ink: **countermark**. In sentences the name is capitalised: Countermark.

## Using the logo

**Do**

- Leave clear space around it at least the width of the stamp on every side
- Use the dark version on dark backgrounds
- Use the mark alone when space is tight (under 120 pixels wide)
- Keep the mark at 16 pixels or larger

**Don't**

- Stretch it, change the stamp's angle, or add shadows and gradients
- Straighten the stamp or move it off the ring's edge
- Recolour the stamp in anything other than Stamp green (or Green on dark)
- Colour part of the wordmark; it's always all Ink, or all white on dark
- Rebuild the wordmark in another font, or put the logo on a busy photo
- Use it in a way that suggests we endorse something we don't (see [TRADEMARKS.md](../TRADEMARKS.md))

## How we write

Countermark talks like an engineer explaining something they built, to another engineer.

- **Start with something real.** A number, a question an agent got wrong, a command. Not "In today's data landscape".
- **Plain words.** "Checks" not "validates at scale". "Wrong" not "suboptimal".
- **Say what it does, then stop.** One example beats three adjectives.
- **Honest numbers only.** Every number in public writing was measured on our own sample data or shared with permission.
- **Never knock the platforms.** Genie, Cortex and Fabric are where our users work. We make their agents easier to trust; we don't say they're bad.

**Words we don't use:** powerful, robust, delve, cutting-edge, seamless, leverage, unlock, elevate, comprehensive, transformative, groundbreaking, game-changing, revolutionary, state-of-the-art, AI-powered (say what it does instead).

**No em dashes** in anything we publish. Use a full stop, a comma or a colon.

### Examples

| Instead of | Write |
| --- | --- |
| "Countermark is a robust, AI-powered evaluation platform for agentic analytics." | "Countermark tells you how often your data agent gets the number wrong." |
| "Seamlessly integrates with your existing stack." | "Reads your existing `az login`, Databricks profile or Snowflake key." |
| "Unlock trust in your AI." | "Score 81/100. Most failures: 'Net Sales' mixed up with 'Sales'." |

## Taglines

- **Main:** Find out how often your data agent gets the number wrong.
- **The story:** Your agent mints the number. Countermark stamps it.
- **Short:** Tests for data agents.
- **For developers:** One command to write the tests. One command to score the agent.

## Terminal style

Screenshots of the CLI are a big part of how we show the product. Keep them consistent:

- dark theme, background `#0E1116`, numbers in JetBrains Mono
- Green on dark `#2FA37A` for `pass`, a light red for `fail`, amber for `unclear`
- sample data only: made-up sales names ("Bikes", "Canada"), never a real company
