# Post-release device health check

The release owner starts this check after every app release and every FFOS
release, including package-only releases. Start when the released app is
available on the intended store track or the FFOS update is available on the
intended update channel. App release tags start the upload jobs, so confirm the
build is available to testers before using it. Assign two house FF1s and one
partner FF1 to operators who can use the released app and observe each display.
Use the partner's normal network and display setup.

The [publish-to-play suite](https://github.com/feral-file/feral-file/issues/3441)
has a [device playback implementation in review](https://github.com/feral-file/ff-regression/pull/2).
It can cast to an FF1 over the LAN hub from a published playlist. Its
[app-controller suite is still planned](https://github.com/feral-file/ff-regression/tree/main/suites/app-controller).
Run this checklist through the installed app so it covers Daily, the Mine grid,
and what an owner sees on the physical display.

## On each phone and FF1 pair

1. Record the app version and store build number from Settings. Match these to
   the full `ff-app` commit SHA in the platform upload or promotion record. Record
   the installed FFOS version from the FF1 settings and match it to the signed
   image's SHA-256 in the build record. For a package-only release, verify the
   updated component versions on the FF1 and use the package release version
   and full `ffos-user` commit SHA from the package build. If a version was
   rebuilt, use the install or update record to identify the exact build.
   Enter `null` when the installed build cannot be tied to a release record.
2. **Daily.** Relaunch the app and open Daily. Confirm that the current
   published artwork and its title or credit appear. When today's work has yet
   to publish, the latest previous work with the fallback notice also passes.
   A blank view, persistent loading indicator, load or refresh error, or
   artwork that disagrees with the published feed fails the check.
3. **Thumbnails.** In Mine, open Favorites or another populated collection with
   at least three works known to have thumbnails. Confirm that actual images
   appear for the selected works. Persistent grey placeholders fail the check.
4. **Cast.** From the app, cast a known playable work that the FF1 is not already
   showing. Confirm that the physical display switches to that work and shows
   it without blank output or visible corruption such as a magenta column. If
   the work is a video or animation, confirm that it advances on screen.

Run the other checks if one fails. Record `fail` when a check was attempted and
the expected behavior did not occur. Record `blocked` when access, rollout, or
another prerequisite prevented the check. For any `fail` or `blocked` result,
include a short reason in `notes` and a link to any screenshot, display photo,
or follow-up issue. Keep evidence access limited to the team and use device
aliases in the report.

## Record the release result

Copy the [example JSON report](examples/post-release-health-check.json) and
replace its sample values. Use `app` for an app release or `ffos` for an FFOS
release. Enter the expected release version and hash under `release`, and link
the release or build run in `release.record`. For an app release, copy the
shipped store build numbers into `release.store_builds` under `ios` and/or
`android`. Include at least one phone for each platform in the release. For
each pair, enter `app.platform` and the installed number in `app.store_build`. Record
observations for all three slots, including any unavailable device. Replace
each `replace-me` with the observed result. Use `null` for unverified build
details and keep the `blocked` reasons visible.

Render the summary locally. Exit `0` means all nine checks passed, all three
tested pairs have both build identities, and each pair ran the released version
and hash for the product being checked. For an app release, the installed
store build must also match the released one on that platform. Exit `1` keeps
the full matrix and marks the result failed. Exit `2` means the report itself
needs correcting.

```sh
python3 scripts/post-release-health-check.py < report.json > summary.md
```

Record the summary in the private `feral-file/feral-file` tracker for both
passing and failing runs. For example, to start a report for an app release:

```sh
gh issue create --repo feral-file/feral-file \
  --title "App 1.2.3 post-release health check" --body-file summary.md
```

Link the report from the internal release record. File or link a regression for
any failed observation. If a device is blocked or the rollout is still pending,
add a fresh summary to the same report after retesting so the first result stays
visible.
