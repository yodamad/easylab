---
icon: lucide/lock
title: Privacy
---

<!-- GDPR Art. 13 information notice for the documentation site.

     Two rules for keeping it true: any new third-party integration — a font, a
     badge, an embedded player, a library, a measurement tool — has to appear in
     the table below in the same commit that adds it, and the audience
     measurement described here is configured in zensical.toml ([project.extra],
     umami_*) and overrides/main.html.

     Careful: reading the .md files is not enough, the theme loads things too.
     To check, build the site (`zensical build`) and collect the hosts that are
     loaded on render out of site/: `<script src>`, `<link href>`, `<img src>`,
     `<iframe src>` pointing off-site. Strings that merely sit inside the
     theme's JavaScript bundle (unpkg.com, api.github.com) are features this
     site does not use, so they are not loaded. -->

# Privacy

This page covers the documentation site at `docs.easylab.yodamad.fr`.

There is no account, no form, no advertising and no cookie of my own. What
remains is what the audience measurement records, and what your browser fetches
from third parties in order to display these pages. Both are described here.

## Who publishes this site

Matthieu Vincent ([@yodamad03](https://me.yodamad.fr)). Contact links are on
[me.yodamad.fr](https://me.yodamad.fr).

## The audience measurement

It uses [umami](https://umami.is), **self-hosted on my own server**. No
analytics company is in the loop, nothing is sold on, and there is no tracking
from one site to another.

Recorded per visit: browser, operating system, device type, screen size,
language, and an approximate location derived from the IP address — country,
region, city. Then, for each page view: the page address and its query string,
the domain and path you came from, the page title, the timestamp, the event
type, and any campaign parameters (`utm_*`, plus the click identifiers some
platforms append: `gclid`, `fbclid` and their equivalents).

Only page views are recorded: nothing is measured about what you do on a page.

**Your IP address and your user agent are not kept** as such: they are used to
work out the location above, the browser and system labels, and a session
identifier, then discarded — there is no column in the database to store them.
That identifier is a pseudonym: it carries no name, no account and no address.

The lawful basis for this measurement is **legitimate interest** (GDPR Art.
6(1)(f)): knowing which pages get read, without trying to know by whom.

## What your browser asks of third parties

Displaying a page of this site sends requests to servers that are not mine. Each
of them sees at least your IP address, your user agent and the page the request
came from.

| Third party | On which pages | Why |
| --- | --- | --- |
| `fonts.googleapis.com`, `fonts.gstatic.com` (Google) | **All** | The site's typefaces (Inter and JetBrains Mono) |

Links to other sites in the documentation (GitLab, GitHub, OVHcloud and so on)
only send a request once you click them.

## Cookies and local storage

**This site sets no cookies of its own** — the audience measurement works
without them.

The theme uses your browser's storage for display preferences (light or dark
scheme) and for search. That data stays in your browser and is not sent
anywhere.

## Retention

The statistics stay on the server that hosts umami, and are kept there for as
long as they serve to follow the site's readership, until I delete them. In
fairness: there is no automatic purge in place at present.

The site is hosted on GitLab Pages, so GitLab logs connections to its own
servers, under its own policy.

## Your rights

The GDPR gives you rights of access, rectification, erasure and objection. It is
only fair to be straight about which of them can be exercised here: the
statistics are not attached to any identifiable person — no account, no stored
IP — so I have no way to find "your" rows in order to show them to you or delete
them. The only erasure available is wholesale, of every statistic the site has;
write to me and we will work out what actually answers your request.

For any request, or to report an error on this page, use the contact links on
[me.yodamad.fr](https://me.yodamad.fr). You may also lodge a complaint with the
[CNIL](https://www.cnil.fr/en), the supervisory authority with jurisdiction
here.

## Opting out

Three ways, easiest first:

1. Run a content blocker that filters umami: the script is called `script.js`
   and posts to `/api/send`.
2. Block the host `tethys.yodamad.fr` in your browser or your DNS resolver.
   Nothing works around that block: collection goes through no relay served
   from this domain.
3. Set `umami.disabled` to `1` in this site's local storage (in the browser's
   developer console: `localStorage.setItem('umami.disabled', 1)`). The
   script then sends nothing from that browser.

The same blocker is enough for the fonts too — the pages stay readable without
them.

Nothing is degraded if you opt out: there is no feature sitting behind the
measurement.
