# LOTUS Licence: what to check before it is published

The text in `LICENSE` is a working draft written for the owner, not legal advice. Have a lawyer who knows software licensing in your country review it before LOTUS is released or sold under it. This page is the list to take to them.

## Decisions it implements
- Personal use and non-production use: free, any number of sites.
- Business use: up to five sites free in total; more needs a commercial licence. A site served for a client counts.
- No selling LOTUS itself, no offering it as a hosted product or control panel without a commercial licence.
- Versions before the licence (up to the last Apache release) stay Apache-2.0.
- Source-available, not open source: do not call LOTUS "open source" in README, website or press.

## Blanks to fill (search for `[[` in `LICENSE`, `README.md`, `GOVERNANCE.md`)
Legal company name and address, licensing contact (a company e-mail, not a personal one), liability cap, governing law and courts, the last version released under Apache-2.0.

## Questions for the lawyer
1. **"Site"** (section 1): one `site` block with its aliases, counted across all servers of an organisation. Is that precise and enforceable? Should a subdomain be a separate Site?
2. **"Personal Use" vs "Business Use"**: where do non-profits, schools, open-source projects, freelancers and a blog with a donation button fall? Today anything that is not personal or non-production counts as Business Use.
3. **Section 5(b)**, the competing-product and hosted-service clause: wording and reach.
4. **Section 6**, contributions: is the licence grant enough, or is a contributor agreement (CLA) needed? Does it work in the contributors' countries?
5. **Section 8**: the carve-out for the Apache-2.0 versions, and the tag that marks the last one.
6. **Sections 9 to 12**: termination and cure period, liability cap, governing law and courts, consumer-law limits.
7. **Dependencies**: `THIRD_PARTY_NOTICES.md` (all MIT, BSD, Apache-2.0 or CC0 today). Confirm that shipping LOTUS under its own licence together with them is allowed as written.
8. **Trademark**: register LOTUS and the logo if the name is to be protected; the licence grants no trademark right.
9. **The commercial licence**: a separate agreement (price, support, term, what a "server" or "site" is for billing) still has to be written.

## Things the licence does not do
- It does not count sites. Nothing in the code limits sites or checks a licence key; the five-site rule is a legal term only. A technical limit would be a separate feature.
- It cannot take back Apache-2.0 for versions already published.
- Some companies refuse non-OSI licences, and Go's package site (pkg.go.dev) will not treat the module as freely redistributable.
- SignPath's free code signing is no longer available (OSI-approved projects only): releases are unsigned until a paid certificate is bought.

## Steps for the owner
1. Tag the last Apache release **before** committing the new `LICENSE` (for example `git tag v0.1.22-apache`), and put that version in section 8.
2. Fill the blanks, get the review, commit.
3. Never ship a build that still contains `[[`.
