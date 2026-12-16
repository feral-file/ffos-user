# Title card

How the Art Computer names a work (feral-file#3615; settled by Sean and Casey on an FF1, 2026-11-24). No label is drawn over the work.

## When it shows

- A title card covers the screen in full black for 10 seconds when a playlist starts and again every hour, over whatever work is on. One work may run all day, so the card does not wait for a change of work.
- The card fades in over the first 900 ms of that time and fades out over 900 ms after it, on the CSS `ease` curve, as on ff-player 3.1.0. A card that is covered or switched off mid-fade leaves from the opacity it had.
- The first card of a playlist stays until the work behind it is on screen, for at most 15 more seconds. An hourly card names the work that is on screen, not one still loading.
- Changing work or sending the same playlist again keeps the hourly clock.
- The owner's label setting governs: with the label Off, no title card shows.
- A work with no title gets no card.

## What it looks like

Sizes are design pixels on a 720-high canvas, scaled by the screen's short edge, so the card holds its proportions at any resolution and rotation. Type is PP Mori.

- Margin: 50 on every side. Background `#000000`, text `#EDEDED`, quiet text `#8A8A8A`.
- Top right: the exhibition's name, which is the playlist's title ("S01:E01 · Test Exhibition #001"), 19, quiet, letter-spacing 0.02em. Shown for multi-work playlists and for a single work when the playlist supplies a curator or a playlist note. A partner credit alone does not identify a curator. A scheduled work also keeps its exhibition name when it differs from the work title. An ordinary single-work cast omits the exhibition line.
- Bottom left: the artist in regular and the title in bold italic, both 44 at line height 1.12, in a column at most 560 wide. When the card has a QR code the column also stops 40 short of the code, so it is the narrower of 560 and the screen width less 260 (two margins, the code and the gap): 460 on a square screen such as Toko's, where long titles wrap sooner than on a wide one. If a collective's credits exceed the available height, the earliest credit lines clip so the work title remains in view.
- Bottom right, when the playlist carries a link: a QR code 120 square, drawn in the text color on the black with no border, its foot on the baseline of the title's last line. "About this work" hangs 8 below it, 13, quiet, starting at the code's left edge.

## The link

The code reads the first web address (`http` or `https`) in the playlist's DP-1 `links`, of 512 characters or fewer; a longer one makes a code too dense to scan. A playlist with no link gets no code. The rule is the same for every publisher, and what page a publisher points it at is the publisher's choice.

Sean and Casey’s selected title-card design uses the authored playlist note as exhibition context. The card itself shows the exhibition name, artist, work title and optional QR. The note body and byline belong to the earlier alternate card forms in ff-player.

A work's year is not a DP-1 field. A title shows a year only when the title carries it.

Code: `render_title_card` and `TitleCardClock` in `src/device_ui.cpp`, `title_card_opacity` in `include/ff/device_ui.hpp`; checks in `tests/device_ui_test.cpp` and `tests/overlay_test.cpp`.
