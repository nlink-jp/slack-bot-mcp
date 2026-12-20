# `users.list` measured (2026-12-20)

Before designing `find_user` (a tool that finds people by name), what `users.list` returns to the bot token was measured on real Slack. No workspace or user ID and no name is written down (the tool printed only counts and the kinds of characters).

## Setting and tools

- The same test app and profile (`dev`) as in Phases 2a–3, with the scope `users:read`.
- `work/measure/users_test.go` (build tag `measure`): reads `users.list` with `limit=200` to the last page and, separately for deleted people, bots and people, counts which name fields are filled and how the normalized forms differ. Names are not printed; a differing character is printed only as its Unicode kind (Han, Hiragana, Katakana, half-width form and so on).

## Results (measurement M8)

- 1 page, 50 people, 75,561 bytes (about 1,511 bytes a person): 40 deleted (34 of them bots), 9 bots not deleted (Slackbot among them), 1 person not deleted.
- People and bots not deleted had `name`, `real_name`, `profile.real_name` and `profile.real_name_normalized` all filled. `profile.display_name` was filled for 1 of 1 person and 1 of 9 bots.
- The top-level `real_name` was empty for the 40 deleted people, whose `profile.real_name` was filled. Names are read from `profile`.
- Deleted people carry `deleted: true` and bots `is_bot: true`. Slackbot does not carry `is_bot` and is told by its ID (`USLACKBOT`).
- **The normalized forms (`*_normalized`) did not remove non-Latin letters.** Three names had non-Latin letters (all deleted); in all three the normalized form kept non-Latin letters and differed from the raw form. The length was the same; the differing characters were "Katakana → Katakana in half-width form" 13 times and "symbol → symbol" twice. **The normalized form turns full-width Katakana into half-width.** This differs from Slack's documentation, which describes it as the name with non-Latin characters removed.

## What the design takes from it

- `find_user` matches `name`, `profile.real_name` and `profile.display_name` and also each one's normalized form: the raw forms alone miss a query written in half-width, the normalized forms alone one written in full-width.
- Deleted people are left out; bots stay, marked `is_bot`. Slackbot is treated as `is_bot` too.
- At about 1.5 KB a person, a page of 200 is about 300 KB, well inside the answer bound (8 MiB).

## Not measured

- With a single person not deleted, how display names fill in a workspace where many people set their own, and reading two pages or more, were not measured. Pages are read with the same `cursor` form as `users.conversations` (Slack's documentation), which the watch and the tools already rely on.

## Afterwards (2026-12-20)

Of "What the design takes from it" above, `find_user`'s matching (on names and `*_normalized` names) is not used, since `find_user` was withdrawn. What the design keeps is reading names from `profile`, `deleted`, and Slackbot as `is_bot` (`get_user`, `list_members`).
