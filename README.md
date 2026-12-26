# kitchensink

A small self-hosted service that keeps an eye on things for you (stock
prices, NFL games, your fantasy football teams, the weather, car adverts,
your calendars, a to-do list, recurring chores, the orders and
bookings in your email, the daily puzzle games you haven't played yet,
a day's progress towards OSRS pets, your Letterboxd watchlist, new
eBay listings and your smart lights) and tells your devices when something happens. Clients get a live dashboard of everything being watched and a
notification for each event.

- **Server**: Go, one binary, SQLite. Runs the monitors on their intervals,
  keeps an event log and serves an HTTP API with a live
  [server-sent events](https://html.spec.whatwg.org/multipage/server-sent-events.html)
  stream.
- **Windows dashboard**: native C++ (Win32, Dear ImGui), in
  [kitchensink-windows](https://github.com/seventy-two/kitchensink-windows).
- **Android app** for phones, tablets and Android TV: Kotlin and Jetpack
  Compose, in [kitchensink-android](https://github.com/seventy-two/kitchensink-android).
- Optional **ntfy** notifier, for phones without a kitchensink client.

## Monitors

| Type | Source | Notifies |
| --- | --- | --- |
| `stocks` | CNBC quotes, plus a week's change from CNBC's daily closes (fetched once a day); `holdings` (largest first) lead the table and the summary, which has every symbol in the table's order (without holdings, the biggest movers first). Each chip has the day's price line (`spark`) from CNBC's intraday chart, fetched at most every five minutes per symbol and only once its quote has moved, with the live price added between fetches. Open, the watchlist is a grid of the same charts (`chips`) with views for today, the week (CNBC's 5D chart, regular sessions, at most every 30 minutes) and the month (its daily closes, once a day), each move from a week or a month ago and each chip linking to CNBC. US shares' lines carry on with after-hours trading and, before the open, show the last session dimmed with the pre-market after it; while there's extended trading the chip leads with that move, tagged `pre` or `ah` | a holding's daily move (any symbol's, without `holdings`) passing each multiple of `movePct`, while its market is open, kept up to date through the day, dropped once it falls back under `movePct` and shown again if it passes it again (a higher level replaces the lower one in Recent); a price crossing a target |
| `nfl` | ESPN scoreboard; the summary is a chip per game today, followed teams' highlighted | kick-off, scores and results for followed teams (a touchdown's score waits up to two minutes for the try, so it's notified once); optionally every result |
| `weather` | [Open-Meteo](https://open-meteo.com) (no key needed); the summary is the next twelve hours | rain due within the hour, frost, strong gusts |
| `autotrader` | AutoTrader UK searches: `searchURL` and/or `searches`, search page URLs copied from the site (no make means every make; `keywords`, `maximum-mileage` and `body-type` (repeat it for several) are understood, and the keywords match AutoTrader's equipment lists, e.g. "auto hold"), their adverts listed together, newest first; `postcode` is added to any without one, `subtitle` replaces the description of the searches, `dealersOnly` keeps to dealers' adverts (asked of AutoTrader too). Changing the searches makes the next check a quiet baseline. Left off the dashboard (as `background`) unless an advert first turned up in the last week (AutoTrader gives no listing date, so it's when the monitor first saw it) | newly listed cars |
| `todo` | a to-do list kept on the server, changed from clients | nothing; ticked tasks clear after `clearAfter` (default `24h`) |
| `chores` | recurring chores planned around each other (below), ticked off from clients | each morning at `remindAt` (default `08:00`), the day's chores |
| `fantasy` | Sleeper and ESPN fantasy leagues, and ESPN's play-by-play | one of your players (bench included) reaching `bigDay` (default 30) fantasy points in the week, in any league; once each |
| `calendar` | iCalendar (ICS) feeds, e.g. Google or Outlook | each timed event, `remindMinutes` (default 10) before it starts |
| `football` | `nfl` and `fantasy` together as one panel (see below) | what each of them notifies |
| `groceries` | food from grocery deliveries (receipts passed on by `mail`), read by Gemini once an order for how long each thing keeps: what goes off within three weeks, soonest first, each with a button for when it's used up or thrown away (action `used` with its ID), and recipes for what's going off soon (below) | nothing |
| `mail` | IMAP (e.g. Gmail) and Outlook mailboxes, read by Gemini for bookings, orders and things to do, which it adds to the calendar, to-do list and chores (below) | nothing itself (each finding is a quiet event); a sign-in code when an Outlook account needs one |
| `battery` | wireless devices' batteries as the Windows client reads them with Squeak (a small Razer tool), sent as `battery` actions (`{"devices":[{"name","battery","charging"}]}`); a background monitor, so its table shows only in clients' diagnostics. A device seen twice (on its cable and through its dongle) counts as charging if either says so. `full` (default 100) is the level that counts as charged | a charging device reaching `full`, once per charge (a new charge starts when it's next seen not charging) |
| `codes` | one-time sign-in codes (2FA, verification) that [trashbox](https://github.com/seventy-two), a mail client, finds in new mail, posted to its hook (`/api/hooks/{monitor}/{secret}`, body `{"from","code","account"}`; `hookSecret` required, `keep` default `10m`). A background monitor. Codes are held in memory only; once `keep` is up each event is rewritten without its code (the saved list of events to wipe has no codes, so a restart can't leave one behind). Clients know code events by their `code:` key: the Android app keeps the code off the lock screen and adds Copy, the Windows client copies it when the notification is clicked | each code, high priority, temporary (`expires`) |
| `newmail` | the unread mail of the last two days from [trashbox](https://github.com/seventy-two/trashbox), a mail client, which posts the whole list to the monitor's hook (`/api/hooks/{monitor}/{secret}`, body `{"mail":[{"key","account","from","subject","date","url"}]}`) whenever it changes and every 10 minutes while it runs; `hookSecret` required, `stale` (default `30m`) is how long without a post before the panel says the list may be out of date, `timezone` default `Europe/London`. A table of sender (account under it), subject and time (closed, just the newest message); each subject opens its `url` (the account's webmail), with `open: trashbox` so the Windows client opens the message in trashbox when it's installed. Background while nothing's unread | none (no notifications for mail) |
| `claude` | how much of the user's Claude plan is used: the five-hour session, the week and any per-model weekly limit (e.g. Fable), each with when it resets. kitchensink can't read it itself, so `cmd/claude-usage` on the PC (run from a Claude Code `Stop` hook, at most every `-every`, 2m) reads Claude Code's login from `~/.claude/.credentials.json` (never refreshing it), asks Claude's undocumented `GET api.anthropic.com/api/oauth/usage` (what `/usage` shows) and sends its `limits` list as a `usage` action (`{"limits":[…]}`). A limit past its reset shows 0%; the subtitle says how old the reading is, shown only on hover (`subtitleHover`). `stale` (default 30m) | none |
| `dailies` | a dailies tracker (a separate app)'s games and today's results: every game, linked and marked once `player` has logged it; the summary is a chip for each (`names` gives them shorter names by game ID), green once played. With `versus` set to the other player, a played game is instead green when won, red when lost and blue when drawn or still waiting on them (the tracker says who won). On the tracker's co-op days, played games are green when they hit the day's target and red when they miss it. A game logged as a co-op win (solved together) is green, "Co-op win". When the tracker has haikudle's haiku of the day, it comes last, green once `player` has written theirs (never won or lost). Its paste button logs a game's share text from the clipboard. `key` is sent as `X-Dailies-Key` when the tracker has a `DAILIES_LOCAL_KEY` | what happened to each paste, logged or not and why, as a temporary event |
| `ebay` | an eBay search, newest listings first, through eBay's Browse API (below): what each listing is (named by Gemini from its keyword-stuffed title, with `gemini`; else the title; uncommon and rare ones say so, with a button that ignores the game from then on: action `ignore` with the listing's ID, after which its listings count as common and their notifications end), its price (an auction's current bid, with the bids) and when it went up; short, the newest three uncommon or rare ones listed in the last day; with none, it's left off the dashboard (as `background`) | each new listing, with its picture; none for those up at the first check or those Gemini rates below `notify`, which are only in the panel |
| `reverb` | [Reverb](https://reverb.com) `searches`, their listings together, newest first, through Reverb's API (below), keeping only those Gemini says are what you `want` (parts, cases and lookalike models turn up in any search): what each is (Gemini's name for it), its condition and a note (the version, say), its price and postage to `shipsTo` (default `GB`; only listings that ship there are found) and when it went up, with a button to turn down one Gemini let through (action `reject` with the listing's ID, after which its notification ends); short, the newest three listed in the last week; with none (they turn up rarely), it's left off the dashboard (as `background`) | each new listing that's wanted, with its picture; none for those up at the first check |
| `letterboxd` | a Letterboxd `user`'s public watchlist, newest additions first, as a table linking each film; short (the clients' compact rows), only films added in the last three days, dated from when the monitor first saw them (films there before it kept dates count as old). With `local` set to an app's name (`watchgrab`), each row also has that app's button, which only clients with the app installed draw (below). It reads the whole list every `fullEvery` (default `1h`) and only the first page, where additions appear, in between, so it can poll often (every 10 minutes, say) | each film added, as a quiet event |
| `screens` | what's booked or on in kino's cinema (`kinoUrl`, read with its bot key `kinoKey`) and on boxset (`boxsetUrl`, asked as `player`), both reached on the same machine: what's playing first, then each booked showing with its start and how fetching it is going, then boxset's next queued episode and how many more are waiting. With nothing booked, queued or playing it's sent as background; while something's on it's relevant | none |
| `reddit` | (stopped working on 17 Nov 2026, when Reddit shut its public RSS feeds) subreddits' public RSS feeds (`subs`, without `r/`): a table each of their `sort` (`hot` by default, or `new`, `rising` or `top`, with `top` the span: `day` by default) posts, up to `rows` (default 15), with the author and age, leaving out posts by anyone in `hide` (e.g. `AutoModerator`) and marking (accent colour) those by anyone in `highlight`, which are shown even past `rows` and in the short view (names ignore case; a trailing `*` matches the start, e.g. `Jagex*` for Old School RuneScape's staff); short, it's the top three of each in one table (a tile per subreddit for clients without that). Reddit lets a program read about one feed a minute, so each poll reads one subreddit in turn, and after a "too many requests" it tries again in 70 seconds (with two subreddits, every 3 minutes is a good interval). With `open` set to an app's name, clients with that app installed open posts in it (a Reddit reader, `lurk`) rather than the browser. Its panel is `calm` (new posts aren't news) and `relevant` while a highlighted post is up (renewed by each poll, for 10 minutes) | nothing |
| `osrs` | [Wise Old Man](https://wiseoldman.net): an Old School RuneScape `player`'s gains since midnight towards pets only: boss kills, Guardians of the Rift, Soul Wars zeal, master clues, and XP in the skills with a pet (not combat; Farming instead counts the patches checked today, from the `farming` monitor), leaving out any whose pet is in `owned` (pet names) or that Dink has reported as a new pet. It asks WOM to update the player each poll and just after midnight, and compares with the last snapshot from before midnight. The table gives each gain's pet drop rate (from the wiki) and, for bosses that have ever given a drop worth `bigLoot` or a pet, the kills since the last one. Short, it's the table's top three rows (`summaryBlock`); the chips are for clients without that. With `hookSecret` set, the RuneLite plugin [Dink](https://github.com/pajlads/DinkPlugin) can make it live (below): kills count as they happen, and drops worth `bigLoot` or more (default 20m) and pets are listed and notify. Drops worth `historyLoot` (default 10m) and pets are also kept for good, and with `publish` set to a file path, every poll writes the player's counts and that drop history there as JSON for a public page to read (petsheet's progress charts), along with the combat achievement tasks Dink reports done (`cas`: each task's name, tier and points, and the latest points total), which petsheet counts before WikiSync catches up. Every collection log item Dink reports from a tracked boss (whatever it's worth, past cheap stacks under 50k; the list of items is TempleOSRS's, fetched daily) is kept too, and with `publishUniques` set to a file path it's written there (petsheet's est. profit); past ones can be added with an `importUniques` action (`[{time, source or metric, id, item, qty, price, kc}]`, e.g. from Loot Logger), which skips ones it already has | `hookSecret` (e.g. `"${OSRS_HOOK_SECRET}"`), `owned`, `historyLoot`, `publish`, `publishUniques` |
| `farming` | RuneLite's Time Tracking plugin, uploaded by the Windows client (below): an Old School RuneScape account's farm runs that count towards the Tangleroot pet (quick patches, trees, fruit trees, hardwoods and the Farming Guild's specials, spirit trees left out), a table each: every patch RuneLite has seen, what's in it, the pet chance at the `player`'s Farming level (from Wise Old Man) and when it's ready, or what it needs. For fruit trees and hardwoods, where every crop gives the same chance, the table's title names the cheapest to plant at GE prices (the OSRS Wiki's), with the gardener's payment unless `protect` is false; trees are always maples, priced the same way. Each row of those tables has the payment and what it costs. The summary is a chip per run | when every patch of a kind (fruit trees, say) has finished growing |
| `lights` | [Home Assistant](https://www.home-assistant.io)'s REST API: a checklist row per light (by its name in Home Assistant), switched from clients (below); the summary says how many are on, then a chip for each one that's on | nothing for light changes; one quiet event if Home Assistant can't be reached for `offlineAfter` (default 30 minutes) |
| `away` | [Home Assistant](https://www.home-assistant.io)'s REST API and history, while switched on from its panel (below); a switch, then a table of what it watches | something watched coming on while nobody's home (motion, a light, the TV, music), high priority; Home Assistant or something watched being out of reach |
| `geprices` | Old School RuneScape Grand Exchange prices from the [OSRS Wiki's real-time prices API](https://oldschool.runescape.wiki/w/RuneScape:Real-time_Prices): a chip per item, open and closed, with its latest price, the day's move and a chart of the day (15-minute averages of the API's 5-minute prices, fetched at most every 30 minutes per item). Items and alerts are changed in the panel's `settings` (below): a row per item with its price, its alert in a box (`150m`, `<150m` for a fall, `>2b` for a rise; `k`, `m`, `b`; with no `<` or `>` it's towards the target from today's price; empty for none) and a bin, then a box to add one by name (or a unique part of it, or its id), optionally followed by a target, e.g. `ascension crossbows 150m`. A change that can't be made (a name matching several items) is said at the top of the settings until the next. Prices are fetched at most once per `minFetch` (default 4m30s, so poll every 5m): one request per item for up to five, the whole list once for more, as the API's rules ask, with a User-Agent saying what's asking; the item list is fetched only to look up a name, once a day at most | the first trade at or past an item's target after it was set (a fall counts an instant-sell, a rise an instant-buy), at high priority; the alert then stays quiet until it's set again (enter it again, even unchanged) |
| `prices` | what a few things cost across UK shops (below): a chip per product with the cheapest new one in stock, where, and a chart of its cheapest by day, then a table each of the cheapest listings, new, used and out of stock, with what each was before its last change. Targets are changed in the panel's `settings` | the cheapest new one reaching its target, or a used one cheap enough next to it, at high priority, once until it's another 2% cheaper or has been back over it; a new one at least 2% under the lowest on record; a followed listing's price moving, or it going out of or back into stock |
| `ai` | which language model each monitor that uses one (`calendar`, `groceries`, `mail`, `ebay`, `reverb`) asks: Gemini or Claude, and the model at each, chosen from drop-downs (below); a `background` monitor, so clients show it with their settings | nothing |

Each monitor also returns a dashboard panel and a short summary (shown when
space is short), polls on its own interval and can ask to be polled sooner
(the NFL monitor polls every 30 seconds while a game is on, the fantasy
monitor every 30 seconds while your players are playing).

### Prices

The `prices` monitor tracks `products`, each with an `id` (its key in the
state, so keep it), a `name`, and `sources`: shops' own search or category
pages, read as `jsonld` (a schema.org ItemList, e.g. Overclockers UK's
categories), `magento` (a Magento shop's search, e.g. AWD-IT's) or `amazon`
(its search; a price there may be a marketplace seller's). A listing counts
if its title matches every regular expression in `match` and none in
`exclude`, and it's between `min` and `max` pounds. `ebay` searches eBay's
Browse API too, new and used apart, with the `ebay` keyset's `clientId` and
`clientSecret`: Buy It Now, in the UK, postage included, from sellers with at
least `minFeedback` percent (default 98) and a score of `minSales` (default
100). `target` is the price to alert at until changed from a client. Used ones are
left out unless `usedUnder` is set: then those at or under that share of the
cheapest new one's price (`0.5` for half) are shown and notified. `follow` lists parts of the URLs of particular listings to hear
about whenever they change.

Shops are read at most once per `minFetch` (default an hour). One that
refuses, or answers with a browser check, is said under the tables and left
until the next check; its last prices stand in for 36 hours.

### Fantasy

The `fantasy` monitor reads rosters from Sleeper (`sleeperUser`: every
league that user is in this season) and ESPN (`espn`: a `leagueId`, plus
the `espn_s2` and `SWID` cookies from a signed-in browser as `s2` and
`swid` for private leagues; `SWID` also identifies your team). Sleeper
players are matched to ESPN athletes by Sleeper's ESPN ID where it has
one, else by name and team. During games it reads ESPN's play-by-play for
games involving your players or team defences, and lists in its panel
touchdowns, gains of `bigPlayYards` (default 20) or more, interceptions
thrown, fumbles lost, 50+ yard and missed kicks, and your defences'
takeaways, sacks, safeties and scores (plays called back for penalties
don't count). It doesn't notify plays: its only event is one of your
players reaching `bigDay` (default 30) fantasy points in the NFL's week,
from each league's own scoring (Sleeper's `players_points`, ESPN's
`rosterForCurrentScoringPeriod`), once per player and week, with each
league's points.
Its summary is a chip per league with your live matchup score (the
week Sleeper shows, which stays on the week just played until midweek, so
Monday night's results are still there the morning after; until it moves
on, Sleeper is asked every 15 minutes); `names` gives leagues shorter
names by ID. Rosters are read again every six hours.

### Football

The `football` monitor runs an `nfl` and a `fantasy` monitor (their
configs as `nfl` and `fantasy`) as one panel. Its summary is a chip per
fantasy league, then at most `games` (default 4) of the week's games, on
one line each: the followed teams' first, then today's games with any of
your fantasy players in them, live ones first, then those to come, then
those over. Its panel is the fantasy matchups, the NFL's week of scores,
then your players' plays, and each part keeps its own state (under `nfl/`
and `fantasy/`).

### Portfolio

The `stocks` monitor can also estimate an account's value and the day's
gain or loss from the same quotes: give it a `portfolio` with `cash` and
`positions`. Each position has `units` of a CNBC `symbol`, priced live and
converted to pounds (USD at CNBC's GBP/USD rate, London prices in pence),
or a fixed `value` in pounds for anything CNBC doesn't quote, e.g. a fund,
which moves by a `symbol`'s daily percentage if one is given (an index for
a tracker). Today's gain counts each position's move from today's
session, or its last session's if its market hasn't opened yet (so before
New York opens it has last night's US moves alongside London's); like a
broker's own figure it leaves out currency moves. Recent days record only
moves from that day's sessions. The panel shows the value, today's gain,
the positions moving it most today and recent days (kept for 30), and the
summary leads with today's gain, marked `lead`. It's all marked private,
for clients to hide.

```json
"portfolio": {
  "cash": 120.50,
  "positions": [
    { "symbol": "AAPL", "units": 10 },
    { "symbol": "BP.-GB", "units": 200 },
    { "name": "FTSE 250 tracker", "symbol": ".FTMC", "value": 1500 },
    { "name": "Managed fund", "value": 800 }
  ]
}
```

### Chores

The `chores` monitor is a to-do list that fills itself. Each chore is due
`every` so many days after it was last done, so doing one late or early
moves the next one with it. Chores that share something (`uses`, e.g. the
washing machine) are spread out so no day has more of them than `perDay`
allows (one each, unless set), and each goes as close to its due day as it
can: the most pressing first, within `flex` days either side (default 1)
before it counts as late, and on its preferred `days` if it has them.
Chores never done start straight away, staggered the same way.

Its panel is two checklists, *Today* and *Coming up* (with the day each is
planned for). Ticking a chore marks it done today, even one not due yet;
unticking it the same day undoes that. Its up and down buttons bring it
forward or put it off a day (a `move` action), and the rest fit around
it; clients without them can put it off with `delete`. Its summary is
only today's chores, each marked done or not (or "Nothing to do"); what's
coming up stays in the panel. It looks like the to-do list's.

```json
"config": {
  "perDay": { "washer": 1 },
  "chores": [
    { "name": "Towel wash", "every": 7, "uses": "washer" },
    { "name": "Bedsheet wash", "every": 14, "flex": 3, "days": ["Sat", "Sun"], "uses": "washer" },
    { "name": "Bins out", "every": 7, "flex": 0, "days": ["Thu"] }
  ]
}
```

A chore's history is kept by its `id`, which defaults to its name in
lower case with dashes, so give it the old `id` when renaming it.

Other monitors (the `mail` monitor) can also tell it a chore was done on
a given day (a `done` action, with `{"day": "2026-10-12"}`), and track
chores of their own with a `track` action (`{"name", "every", "last"}`),
for reordering things bought regularly. Those go in a third checklist,
*Reorders*, due when the last lot has likely run out; ticking one means
it's been ordered, and its delete button stops tracking it for good.

### Calendars

The `calendar` monitor merges any number of ICS feeds into one view of the
next `days` days, one table per day, and links each event's Teams, Meet or
Zoom call. Recurring events, exceptions and moved instances are handled.
With `explain` set (a Gemini API key, and optionally a little `context`
about you), each event shown gets a subtitle from Gemini, found with Google
Search, listing what it is, when and where (e.g. "Eagles v Jaguars ·
14:30 kick-off · Tottenham Hotspur Stadium, London"), or none when
there's nothing to add. A note is made when an event first shows and
again on its day, for the latest details; if Gemini is unavailable the
calendar shows without them. Naming places you go regularly in the
`context` ("their local cinema is the Odeon in Bristol") lets Gemini fill
in a film's screening or a venue for titles that don't say; changing the
`context` makes every note again.

Other monitors can add events too (the `mail` monitor's bookings): an
`upsert` action with a `calendar.Added` as its data adds or replaces one
by its `key`, and `remove` takes it away. They show alongside the feeds',
with their `source` and own `detail` in place of a Gemini note, and
reminders like any other event. One a feed already has (the same start,
and a word in common) is left out.

Each feed's address is a secret, so put it in the environment:

- **Google Calendar**: Settings → the calendar → *Integrate calendar* →
  *Secret address in iCal format*.
- **Outlook / Microsoft 365**: Settings → Calendar → *Shared calendars* →
  *Publish a calendar*, with *Can view all details*, then copy the ICS link.
  Some work accounts don't allow publishing.

### Mail

The `mail` monitor reads your email for what belongs on the dashboard,
and shows none of the mail itself. Each new message whose subject looks
like an order, booking, ticket, appointment, delivery or a change to one
is passed, with its text, to Gemini; nothing else leaves the server.
Gemini says what in it is worth keeping, and the monitor passes that on:

- **Calendar**: tickets, reservations, travel, appointments and booked
  delivery slots, as events from "Email"; a later email about the same
  booking (by its reference) moves or cancels it.
- **Delivered parcels**: an email saying a parcel has come (within two
  days) raises a notification, marks its calendar event "Delivered" (on
  the day it came) and adds a to-do to pick it up.
- **To do**: things the email asks you to do by a date, such as returning
  something or checking in.
- **Chores**: the chores in `choresDone` ticked off on the day of an email
  that shows them done (placing the weekly shop), and everyday things
  bought again and again (dishwasher tablets, coffee) tracked as
  reorders, due again after the time between your orders, or Gemini's
  guess until there are two.

The first time, it reads back `lookbackDays` (default 365), which finds
bookings still to come and how often you reorder things; past events and
old to-dos are skipped. Its panel, which clients keep with their settings
rather than on the dashboard (unless an account needs signing in), lists
what each email added.

```json
"config": {
  "accounts": [
    { "type": "imap", "name": "Gmail", "user": "${GMAIL_USER}", "password": "${GMAIL_APP_PASSWORD}" },
    { "type": "outlook", "name": "Outlook", "clientId": "${OUTLOOK_CLIENT_ID}" }
  ],
  "gemini": { "apiKey": "${GEMINI_API_KEY}", "context": "Lives with their partner in Bristol." },
  "choresDone": { "waitrose-order": "a Waitrose groceries order being placed" }
}
```

- **Gmail** (`imap`, `imap.gmail.com:993` by default): turn on 2-Step
  Verification, then make an app password at
  [myaccount.google.com/apppasswords](https://myaccount.google.com/apppasswords).
  It reads `INBOX` unless `folder` says otherwise, and never marks mail
  read.
- **Outlook** (`outlook`, through Microsoft Graph): Outlook.com no longer
  takes passwords, so register an app in the
  [Microsoft Entra admin centre](https://entra.microsoft.com) (App
  registrations → New registration; *Personal Microsoft accounts only*; no
  redirect URI), turn on *Allow public client flows* under
  Authentication, and give its *Application (client) ID* as `clientId`.
  The panel then shows a code to enter at microsoft.com/devicelogin; once
  signed in, the monitor stays signed in. For a work or school account,
  set `tenant` (it defaults to `consumers`).

`calendar`, `todo` and `chores` name the monitors to add to (by default
those IDs; empty leaves one out), `reorders: false` turns reorders off,
and `ignoreFrom` skips senders whose address contains any of its strings.

`groceryReceipts` picks out a grocery delivery's receipt, by sender and
subject (each matches if it's contained, ignoring case), e.g.
`[{"from": "waitrose.co.uk", "subject": "order receipt"}]`; each one up
to a week old is passed to the `groceries` monitor (or the one
`groceries` names), with its PDF attachments, as action `order`.

### Groceries

The `groceries` monitor keeps track of the food from grocery deliveries.
It reads each order once: Gemini is given the receipt (the email and any
PDF of it, which is where Waitrose lists everything delivered) and lists
the food and drink that came, after substitutions, with where it's kept
and how many days it keeps; a second email about an order already read
(found by its order number) isn't read again. Non-food is left out, and
food with egg in it is marked (it shows "has egg" and recipes leave it
out).

Things that keep for two months or more (flour, rice, tins, frozen food)
are staples: they're taken to be in until their use-by (a year at most),
however long ago they came, and recipes may use them. To learn what's
usually in, older receipts can be sent with `"past": true` in the
action's data; they're read however old they are (others over two weeks
old are ignored), and what's perishable in them is already gone.

The panel lists what goes off within `showDays` (default 21), soonest
first, red on its last day, amber within `soonDays` (default 3); things
that last longer are only counted. Each row has a button for when it's
been eaten or thrown away. Something gone off stays listed for `goneDays`
(default 1); everything from an order is forgotten `forgetDays` (default
28) after it came. Below are `recipes` (default 3) suggestions that use
up what's going off within `soonDays` and otherwise what you have, asked
for only when what's going off changes (they assume only salt, pepper and
oil beyond what you've bought): something new comes into that
window, a day passes, or something's marked used (after two minutes, so
several can be marked at once). Its short view is a chip for each thing
going off soon, with its day.

```json
"config": {
  "gemini": { "apiKey": "${GEMINI_API_KEY}", "context": "Cooks for two." }
}
```

`gemini.model` defaults to `gemini-3.8-flash`.

### eBay

eBay turns away requests for its search pages that don't come from a
browser, so the `ebay` monitor uses its official Browse API, which needs a
free developer account: at [developer.ebay.com](https://developer.ebay.com)
create an application keyset for **Production**, and give its App ID and
Cert ID as `clientId` and `clientSecret`. The search is a `searchURL`
copied from the site (its keywords and category are used; the sort is
always newest first) or a `query` and `category`. `name` says what's
listed, to help Gemini name things. Gemini also rates each listing
`common`, `uncommon` or `rare` for a collector, from what it knows of the
thing itself (not the seller's "RARE" or the price): rare is a famous game
(often a console one) whose boxed PC copy seldom turns up, or a special
version of a box; uncommon the same, less striking; everything else
(DOS-era PC classics, expansions, sealed copies, other platforms, obscure
games, anything after about 2004) is common; `notify` is the least rarity that
notifies; the rest make no event and are only in the panel (empty: every new listing).

`grails` are games always worth having: a tier above rare (`grail`,
highlighted, notified at high priority) whatever the model says, matched
against its name for a listing (or any game in a lot) ignoring capitals and
punctuation; an entry ending in `*` matches every name starting with it,
e.g. `"Metal Gear Solid*"`. Each price shows the cheapest postage eBay
quotes, marked when it's over half a Buy It Now price (an auction's final
price isn't known, so auctions aren't judged).

```json
"config": {
  "searchURL": "https://www.ebay.co.uk/sch/i.html?_nkw=big+box+pc&_sacat=0",
  "clientId": "${EBAY_CLIENT_ID}", "clientSecret": "${EBAY_CLIENT_SECRET}",
  "name": "a boxed PC game", "notify": "uncommon",
  "grails": ["Wipeout", "Metal Gear Solid*", "Worms Armageddon"],
  "gemini": { "apiKey": "${GEMINI_API_KEY}" }
}
```

With `deals`, each Buy It Now listing in pounds that's uncommon, rare or
grail has its asking price (postage included) judged once a price: a good
deal, fair or overpriced, with a fair range, from the model with web search
for what such things sell for (in tests, told the price with search did
best: without search it goes along with whatever's asked). `prices` are
fair prices you know, by game name as for `grails`; they settle any Buy It
Now listing of that game without asking (under 80% is a good deal, over
125% overpriced). Each row also has a bin button (action `hide`, cell
action `icon` `"delete"`) that hides that one listing for good and ends its
notification, while its game is still looked for; the cross (`ignore`)
ignores the whole game.

`owned` lists things you have, by name as for `grails` (Roman numerals
match digits, so "Quake III Arena" covers "Quake 3 Arena", and a leading
"NVIDIA", "ATI" or "AMD" is ignored): their listings are left out.
`sections` are more searches shown as their own tables in the same panel,
each with a `title`, `queries` (searched one by one and merged, newest
first; eBay takes about 100 characters and `(a, b)` for either), a
`category`, a `kind` saying how the model names and rates them (`games` or
`gpus`, for collectable graphics cards up to the RTX 2080's generation),
and its own `grails`, `prices`, `owned`, `limit` and `notify`:

```json
"sections": [{
  "title": "Graphics cards", "kind": "gpus", "category": "27386", "notify": "rare",
  "name": "a graphics card", "queries": ["(voodoo, geforce 256, geforce3, ti 4600)", "(gtx titan, titan v)"],
  "owned": ["GeForce 8800 GTX"]
}]
```

`TestLiveCompare` (in `monitors/ebay`, run with `EBAY_LIVE_COMPARE` set)
rates the newest listings with Gemini and with Claude and lists where they
differ.

### Reverb

The `reverb` monitor needs a Reverb personal access token (reverb.com,
My Account, API & Integrations; read access is enough) as `token`. Each of
`searches` is a search on the site; a listing found by several is shown
once. With `gemini`, each new listing is checked once against `want`,
which says in plain words what's wanted and what isn't (versions to leave
out, model codes sellers use in place of a name); without it, every listing
is shown, and changing `want` has every listing checked again (without
reporting them as new). Prices are in `currency` (default `GBP`);
`maxPostage` (in that currency) leaves out listings whose postage costs
more.

```json
"config": {
  "searches": ["ibanez xiphos", "ibanez xpt", "schecter km-6"],
  "token": "${REVERB_TOKEN}",
  "want": "An Ibanez Xiphos (an XPT model; sellers often give only the code), or a Schecter KM-6 Mk I or Mk II, not the Mk III.",
  "gemini": { "apiKey": "${GEMINI_API_KEY}" }
}
```

### OSRS

Wise Old Man only knows what the hiscores said when it last updated, so
on its own the panel lags by up to the poll interval. For live updates,
install [Dink](https://runelite.net/plugin-hub/show/dink) from the
RuneLite plugin hub and add the monitor's hook,
`https://<host>/api/hooks/osrs/<hookSecret>`, to its webhook URLs (one per
line, so it can still post to Discord). Then turn on:

- **Kill Count**, with the interval at 1: every boss kill, raid and
  Tempoross or Wintertodt count.
- **Loot**, with **Min Loot value** (an item's) at the panel's `bigLoot`
  (20m) or lower, or at `historyLoot` (10m) to fill the drop history.
  Drops worth `bigLoot` in all are listed and notify.
- **Clue**, for master clue counts and big clue rewards.
- **Pet**: listed and notified at high priority.
- For skill XP at each login, put the same URL in **Advanced → Custom
  Metadata Handler**.
- **Chat**, with the message types at Game and the pattern
  `You've caught a*chinchompa*`: each chinchompa caught counts towards
  the baby chinchompa at its own rate (grey, red or black). Other chat
  messages are logged and ignored. A catch refreshes the panel at most
  once a minute.

Hunter isn't counted by XP: its pets come only from chinchompas and
Wyrmscraig's goats (the goat plugin's count, below), so the panel has a
row for each with the chance at least one of the day's catches gave the
pet, at the Hunter level the XP gives.

With `profileFile` set to the RuneLite profile file where plugins keep
their settings, the Windows client uploads two plugins' counts from it
when they change (looking every minute), and the published file has them too: the Delve Calculator's
Doom of Mokhaiotl delve levels completed from 6 on (`doom_delve_6` to
`doom_delve_9`, 9 being past 8), which is what Dom's chance depends on
(the hiscores only count level 8s), and the goat hunting plugin's goats
caught (`goats_caught`), each a roll for Mr McGroot.

Past drops can be added to the history with the action `importDrops`,
whose `data` is a list of `{time, source, item, id, value, kc, rarity,
approxKC}` (e.g. from RuneLite's Loot Logger files): sources are matched
to the tracked bosses (anything else is dropped) and drops already there
(same time and item) are skipped.

Notifications from other accounts and from leagues or Deadman worlds are
ignored. Each one has the monitor poll, but it asks WOM to update at most
every 6 hours (the hiscores only change at logout), so skill XP between
logins comes from Dink's login summary. WOM's API is unreliable, so its
failures are only logged: the panel carries on with the last stats it gave
(kept in state across restarts) plus Dink's, and asks again after 30
minutes. Kill counts
for bosses the hiscores don't rank yet start from the first kill Dink
reports that day, rather than counting every earlier kill as today's.
Big drops from before Dink can be filled in with a `lastBig` action,
`{"type":"lastBig","data":{"vorkath":1020}}`: the kill count of the last
one by WOM metric (RuneLite's Loot Logger plugin keeps the history, with
each drop's price at the time). Screenshots are dropped; turn them off unless Dink also posts to
Discord, as bodies over 1MB are refused.

### Farming

The game doesn't publish farming patches, but RuneLite's Time Tracking
plugin records each one it sees, with when, in RuneLite's profile file
(`%USERPROFILE%\.runelite\profiles2\$rsprofile--1.properties`). The
monitor asks for that file's `timetracking.rsprofile.` lines as an
`upload` (see the API), which the Windows client sends whenever they
change, and predicts each patch exactly as the plugin does: its tables
(`monitors/farming/runelite.go`) are generated from RuneLite's source at a
fixed commit by `go generate ./monitors/farming` (bump the commit in
`gen/main.go` for new patches). It follows the account RuneLite last saw
a patch for, unless `profile` names one (the key after
`timetracking.rsprofile.`). Keep the plugin on, and visit patches with
RuneLite running: like the plugin, it only knows what it's seen.

Each upload is also read for Tangleroot rolls: a tree seen just checked,
or any patch seen just planted (which follows a check or a final
harvest), counted once per crop. The farming monitor sends the last two
days of them to the `osrs` monitor (or the one `osrs` names; `"-"` for
none) as an action of type `farming`, and its Farming row is the
patches rolled since midnight, with the chance that at least one gave
the pet at each crop's own rate, in place of Farming XP (which the
hiscores only have after logout). The Farming level for the rates is
kept across restarts, as Wise Old Man doesn't always answer.

### AI models

The monitors that ask a language model (calendar notes, mail, groceries,
eBay and Reverb) go through the `ai` package, which sends each request to
Gemini (the Interactions API) or Claude (the Messages API, with structured
outputs, low effort, and web search where Gemini would use Google Search).
Each still takes its `gemini` (or `explain`) config as before, and its
`model` there is the Gemini model it starts on.

The `ai` monitor shows a row per monitor with three drop-downs: who it asks,
its Gemini model and its Claude model (`claude-haiku-5-5` until one is
picked). Picking one sends action `choose` with ID `<monitor>/provider`,
`/gemini` or `/claude` and the value as text; the choice is saved in the
database and used from the next request. The lists come from each
provider's models API (refreshed every `refresh`, default `12h`): Gemini 3
text models, and current Claude models that take structured outputs and low
effort. Claude's key is the `ANTHROPIC_API_KEY` environment variable (or
`claudeKey`); Gemini's for the list is `geminiKey`.

```json
{ "type": "ai", "title": "AI models", "interval": "1h", "config": { "geminiKey": "${GEMINI_API_KEY}" } }
```

### Lights

The `lights` monitor reads and switches lights through Home Assistant's
REST API, at `url` with a long-lived access token (made on your Home
Assistant profile page, under Security) as `token`, e.g.
`"${HOMEASSISTANT_TOKEN}"`. It shows every light, by name, unless given
`lights` (entity IDs, shown in that order) or `areas` (Home Assistant
area names or IDs, whose lights follow by name). A light in `lights` that
Home Assistant no longer has is shown as unavailable, so a renamed entity
ID is noticed.

The panel is a checklist with a row per light, drawn as on/off switches
(`switch`), its brightness ("40%", "on") or "Unavailable" as the row's
subtitle. Short, the panel is every light as a small button (`buttons`, in
its summary block), each opening that light's controls. For clients without switches, a ticked row is a light that's
**off**, so ticking a row turns it off and unticking it turns it on (the
clients' checklists offer their up and down buttons only on unticked
rows, which here are the lights that are on). Those buttons make a light
brighter or dimmer, stepping between `levels` (default 10, 25, 50, 75 and
100%). The actions are `toggle` and `move` (`up` or `down`) with the
light's entity ID, and `brightness` with a percentage as text (`0` turns
it off). For scripts, the ID `all` acts on every light: toggling turns
them all off if any is on, else all on.

Lights named alike but for a number at the end (Hallway 1, Hallway 2),
listed next to each other, are a room: a row for the room as a whole,
titled "Hallway" with ID `room:Hallway`, comes before them, on while any
of them is on, its subtitle "Both on" or "1 of 2 on", its slider at their
average brightness. Every action takes it, acting on all the room's
lights as `all` does on every light. The rooms' rows aren't in the
summary, which counts lights. Clients join a room's lights into one
button with its row at the head (Hallway | 1 | 2).

Each row that can dim also has a brightness slider (sending `brightness`),
and each that takes colour a colour swatch (sending `colour`, with text
`#rrggbb` for any colour or a temperature like `2700K` for a white). Its
presets are the whites within the light's range (candle to daylight) and,
for colour bulbs, eleven hues; the wheel offers any colour (its hue and
saturation: brightness stays the slider's). The Windows and Android
clients draw both, in place of the up and down buttons.

It polls (every 15 seconds suits it; Home Assistant answers from memory),
and after an action it polls straight away and again 10 seconds later,
for lights that report their new state late. When Home Assistant can't be
reached (it's on a home network, so the server reaches it through a
tunnel) the panel keeps the last state with the error, and only an
outage longer than `offlineAfter` (`"0s"` for never) makes an event:
one quiet one, updated with how long it lasted when it's back.

```json
"config": {
  "url": "http://homeassistant.local:8123",
  "token": "${HOMEASSISTANT_TOKEN}",
  "lights": ["light.desk_lamp", "light.bedside"],
  "areas": ["Living room"]
}
```

### Away

The `away` monitor watches a home through Home Assistant while nobody's in.
Switch it on from its panel when you leave (action `toggle` with ID `watch`,
or `on` and `off` for scripts); it raises one event straight away, which
shows that alerts arrive. From then, each thing in `watch` that comes on
raises a high-priority event with its `name` and the time. Entities can
share a name, to alert as one. A media player counts as on unless it's off,
in standby, idle or paused.

What comes on and goes off between polls, or during an outage, is found in
Home Assistant's history. The same name stays silent for `again` (default
10 minutes) after an alert. If Home Assistant, or something watched, is out
of reach for `offlineAfter` (default 10 minutes), an event says so, as it
can't see then.

With `person` set, nothing alerts while they're home, and once they've been
home for `homeAfter` (default 5 minutes) it switches itself off.

```json
"config": {
  "url": "http://homeassistant.local:8123",
  "token": "${HOMEASSISTANT_TOKEN}",
  "person": "person.me",
  "watch": [
    { "entity": "binary_sensor.hallway_motion", "name": "Motion in the hallway" },
    { "entity": "media_player.tv", "name": "TV on" }
  ]
}
```

## Running it

```sh
go build ./cmd/kitchensink
cp kitchensink.example.json kitchensink.json   # then edit it
KITCHENSINK_TOKEN=$(openssl rand -hex 32) ./kitchensink -config kitchensink.json
```

`-check` validates the config and exits. `deploy/` has an example systemd
unit and nginx location.

### Config

```json
{
  "listen": "127.0.0.1:6030",
  "database": "kitchensink.db",
  "token": "${KITCHENSINK_TOKEN}",
  "notifiers": [{ "type": "ntfy", "config": { "url": "https://ntfy.sh/your-topic" } }],
  "monitors": [
    { "type": "stocks", "interval": "5m", "config": { "symbols": ["AAPL", ".FTSE"], "movePct": 5 } }
  ]
}
```

- `${NAME}` is replaced with an environment variable, so tokens and
  personal details (postcodes, search URLs) can stay out of the file.
- Each monitor takes `id` (defaults to the type; needed only when you use a
  type twice), `title`, `interval` (default `5m`), `disabled` and its own
  `config`. Unknown fields are errors, so typos show up at startup.
- See `kitchensink.example.json` and each monitor's `Config` type for the
  options.

## API

Every `/api` request needs `Authorization: Bearer <token>`.

| Request | Returns |
| --- | --- |
| `GET /api/monitors` | `{"monitors": [Snapshot...]}`, in config order |
| `GET /api/events?since=ID&limit=N` | `{"events": [Event...]}` after `since`, or the latest `limit` (default 100) |
| `GET /api/stream?since=ID&heartbeat=S` | a server-sent events stream (below) |
| `POST /api/monitors/{id}/refresh` | 202; the monitor polls now |
| `POST /api/monitors/{id}/actions` | 204; applies a JSON action such as `{"type":"add","text":"Bins"}`, `{"type":"toggle","id":"…"}` or `{"type":"delete","id":"…"}` (some take a `data` object too), then polls. 400 for an action the monitor refuses, 405 for a monitor that takes none |
| `POST /api/hooks/{id}/{secret}` | 204; a webhook for a monitor that takes them (`osrs`), with the monitor's secret in the URL instead of the token. The body is JSON, or a Discord-style multipart form whose `payload_json` part is (other parts, such as screenshots, are dropped) |
| `GET /healthz` | `ok`, no token needed |

The stream sends:

1. `event` for each event after `since` (or the `Last-Event-ID` header),
   so a client that reconnects catches up on what it missed;
2. `snapshot` for every monitor;
3. `ready`, with `{"last": ID}`;
4. then `event` and `snapshot` messages as they happen, and a `: ping`
   comment every `heartbeat` seconds (default 30, 5 to 900).

Each `event` message carries the event's ID as its SSE `id`.

**Event**: `id`, `monitor`, `key`, `time`, `title`, `body`, `url`, `image`,
`priority` (`low`, `normal`, `high`), `quiet`, `updated`, `expires` and `until`. Quiet events go
in the history but shouldn't raise a notification. An event with `expires` is
temporary: it matters only until then (the dailies' paste outcomes), so
clients show it apart from the history while it lasts, then drop it. An event
with `until` stops being relevant then (a weather alert once its hour or
day has passed): clients show it in the history as usual, then drop it.
Events below `high` priority get one a day after they happen unless their
monitor sets its own; high-priority events stay until cleared. A monitor can update an
event it raised earlier (e.g. a price move that's since changed); the
stream then sends it again with the same `id` and an `updated` time, and
clients replace their copy without notifying. A client that reconnects
with `since` also gets the events it had that were updated after event
`since`.

**Snapshot**: `monitor`, `kind`, `title`, `updated`, `error` (the last
poll's, with the last good blocks kept), `subtitle` (what it's watching, when that isn't obvious, e.g. a car
search's filters), `subtitleHover` (show the subtitle only on hover, in place of when it was updated: Claude's "Read 9m ago"), `timely` (true while when it was updated matters: always
for the watchlist and AutoTrader, while a game's on for NFL and fantasy;
the Windows client only shows a panel's age then, on hover), `relevant`
(`from`, which may be absent, and `until`: when the panel matters most,
e.g. while a game's on, from an hour before a calendar event until it ends,
or for half an hour after Dink last heard from the OSRS player, or while
a J-Mod's post is up on Reddit; the Windows client puts such panels at
the top when it orders them by what's new), `calm` (true when a change to
the summary isn't news, like Reddit's hot posts turning over: clients that
order panels by what's new keep it low unless it's relevant or has had an
event), `background`
(true for a monitor that only feeds others, like `mail`, or that has nothing
worth seeing at the moment, like `reverb` with no listing this week: clients
leave it off the dashboard and show it with their settings), `paste` (if set, the
panel has a button, with this as its tooltip, that sends a `paste` action
with the clipboard's text, e.g. the dailies' share text), `settings` (if set,
blocks for changing what the monitor watches, e.g. `geprices`' items and
alerts, which clients show in a window opened from a settings button on
the panel rather than on the dashboard), `upload` (if
set, `path`, with `%VARS%`, and `prefixes`: a file on the client's machine
the monitor wants, whose lines starting with one of the prefixes clients
that can read it send as an `upload` action, `{"type":"upload","text":
"..."}`, when they start and whenever those lines change, looking every
few seconds or every `every` seconds; the farming monitor's RuneLite data,
and the osrs monitor's plugin counts once a day), `blocks` and `summary`: a few
stats (as in a `stats` block) worth seeing at a glance, which clients show
instead of the blocks when space is short, and `summaryStyle`: empty for
label/value/detail tiles, or `chips` for small blocks of the same,
underlined in each stat's tone (the watchlist's daily moves, the hourly
forecast, today's NFL games). A chip's `spark` is a small line chart drawn
under its label and value: `points`, evenly spaced; `ext`, carrying on
dotted after a tick (the watchlist's pre-market or after-hours trading);
`base`, a level drawn faintly (the previous close); `tone` and `extTone`
for the two lines; and `faded` to dim `points` once their session is
over. A stat's `tag` is a word drawn small after its value (`pre`, `ah`). `summaryBlock`, if set, is one block that clients
able to draw it show in place of the summary, so the panel looks the same
short (the OSRS table's top rows). A stat or block marked `private` holds personal
figures, e.g. money, which clients can hide; a stat marked `lead` is set
apart from the ones after it (the portfolio's day before the watchlist's
moves), and one with a `url` opens it when clicked (the dailies' chips).
A stat's `brief`, if sent, replaces its value where space is tightest (the
Windows client's ultra compact lines); an empty one leaves only the label
(Food names the day only up to tomorrow).
A stat marked `bar` is drawn as a bar filled to its `level` (0 to 1), its
value small beside the label (Claude's limits); clients that don't know it
draw the value.
Every monitor is
drawn from the same few block types, so clients need no per-monitor code:

| Block `type` | Fields |
| --- | --- |
| `stats` | `stats`: `label`, `value`, `detail`, `tone`, `series` (a sparkline), `icon` (a weather picture by the value: `sun`, `moon`, `sun-cloud`, `moon-cloud`, `cloud`, `fog`, `drizzle`, `rain`, `showers`, `snow` or `storm`), `level` (0 to 1, drawn faintly behind the chip as a chart joined to its neighbours', e.g. the chance of rain; 0 draws along the bottom, absent draws nothing); `chips` (draw them as a grid of chips, e.g. the watchlist's charts) and `views` (`label` and `stats` each: sets to switch between, e.g. Today, 1W and 1M; `stats` is the first's) |
| `table` | `columns` (`title`, `align`, `fill` for the column that takes spare width) and `rows` of cells (`text`, `tone`, `url`, `detail` for a smaller line under the text, `open`: an app on the client's own machine to open `url` with, where it's installed (else the browser opens it as usual), and `local`: `{"app", "arg"}`, a button for an app on the client's own machine, e.g. the watchlist's downloader, drawn only by clients that have it; and `action`: `{"type", "id", "label", "icon"}`, a button that sends the monitor that action, with `label` saying what it does, e.g. eBay's ignore, and `icon` `"delete"` for a bin rather than a cross (eBay's hide); and `choice`: `{"action", "id", "value", "options": [{"label", "value"}], "hint"}`, a drop-down in place of the text that sends `action` with `id` and the picked option's value as text, e.g. the `ai` monitor's models; clients that don't draw it show `text`; and `input`: `{"action", "id", "value", "hint"}`, a text box in place of the text, starting with `value` (`hint` while empty), that on Enter sends `action` with `id` (if any) and what was typed as text, e.g. `geprices`' alerts; clients that don't draw it show `text`) |
| `list` | `items`: `title`, `subtitle`, `detail`, `url`, `open` (as for a table cell), `image`, `tone` |
| `checklist` | `items` (`id`, `title`, `done`, `tone`) with checkboxes that send `toggle` and `delete` actions; `addHint` adds a box for `add`, `deleteHint` names what delete does when it isn't deleting (the reorders' "Stop tracking") and `noDelete` leaves it out; `movable` adds up and down buttons that send `move` with text `up` or `down` (reordering the to-do list), named by `upHint` and `downHint` when they do something else (the chores' days); `switch` draws items as on/off switches, on while not `done` (the lights); an item's `slider` (`value` 0-100, `action`, `hint`) is a control that sends its `action` with the new value as text when let go, and its `colour` (`value` `#rrggbb`, `action`, `wheel` for any colour, `presets` of `label`, `value` sent, `show` drawn) a swatch that opens a picker sending its `action` with the colour (the lights) |
| `text` | `text` |

Tones are `good`, `bad`, `warn`, `muted`, `accent`, or empty for plain text.

## Writing a monitor

A monitor is a package that implements `monitor.Monitor` and registers a
factory:

```go
package mything

func init() {
	monitor.Register("mything", func(raw json.RawMessage) (monitor.Monitor, error) {
		var c Config
		if err := monitor.Decode(raw, &c); err != nil {
			return nil, err
		}
		return &Monitor{cfg: c}, nil
	})
}

func (m *Monitor) Poll(ctx context.Context, env monitor.Env) (monitor.Result, error) {
	// Fetch with env.HTTP; keep anything between polls in env.State.
	return monitor.Result{
		Blocks:  []monitor.Block{{Type: monitor.BlockText, Text: "hello"}},
		Summary: []monitor.Stat{{Label: "Status", Value: "fine"}},
		Events:  []monitor.Event{{Key: "something-2026-10-10", Title: "Something happened"}},
	}, nil
}
```

Then import it from `cmd/kitchensink/main.go` and add it to the config.

- A monitor that clients can change (like `todo`) also implements
  `monitor.Actor`. The engine never runs `Act` alongside `Poll`, and polls
  straight after, so changes show at once. Wrap `monitor.ErrBadAction` for
  actions it can't do.
- A monitor that takes webhooks also implements `monitor.Hooked`: its
  `HookSecret` guards `POST /api/hooks/{id}/{secret}`, and each hook
  arrives at `Act` as type `monitor.HookAction` with the JSON as data.
- A monitor can act on another, as a client would, with `env.Act` (the
  `mail` monitor adds to the calendar this way). It's nil without an
  engine, and a monitor can't act on itself.
- Event keys only need to be unique within the monitor. The engine drops
  any key it has seen before, so a monitor can report the current state on
  every poll without repeating notifications.
- `monitor/monitortest` has an in-memory `State`, an `Env` with a fixed
  clock and a server that replays saved API responses; the bundled
  monitors' tests show how to use them.

## Licence

MIT
