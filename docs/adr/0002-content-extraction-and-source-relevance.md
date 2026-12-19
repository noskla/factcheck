# ADR 0002: Layered content extraction and relevance-filtered evidence

- Status: accepted
- Date: 2026-12-19

## Context

The first real-world analysis (oko.press article about Grzegorz Braun)
produced a wrong result: unrelated same-site subpages as sources
(`/kategoria/multimedia`, `/audio`) and 0/100 misinformation/manipulation
scores. Root cause analysis showed a cascade:

1. The site is a Next.js SPA; the article body lives in an embedded
   `__NEXT_DATA__` JSON blob, not in semantic HTML. The extractor stripped
   `<script>` tags and recovered only 89 characters of navigation boilerplate.
2. That boilerplate became the search query, so the search engine returned
   pages matching the nav words ("Audio", "Kategorie", "Multimedia").
3. The model received 89 characters of navigation plus unrelated sources, so
   it had nothing to assess and defaulted to 0/0.
4. Auto-extracted source "quotes" were the same boilerplate, misrepresenting
   the sources.

A second bug: the listing-page heuristic counted raw `<a>` tags against total
text, misflagging genuine news articles (rmf24, polityka) that carry many
navigation/related links.

## Decision

- **Layered extraction** (`internal/analysis/extract.go`): compare semantic
  HTML, JSON-LD `articleBody`, and embedded state JSON (`__NEXT_DATA__` /
  Apollo `content.blocks[].text`), and keep the dominant clean body rather
  than the first to cross a threshold. HTML boilerplate (nav/header/footer/
  aside/figure/caption/credit/share/related) is removed first.
- **Raise the article threshold** to 400 runes of real prose so
  boilerplate-only pages are rejected as unprocessable instead of being
  mis-analyzed.
- **Topic-focused search query** built from the article title + leading
  content, not the raw first bytes of the page.
- **Candidate filtering** (`internal/sources/filter.go`): exclude the
  submitted article's registrable domain (independence), non-article
  section/listing/utility URL patterns, and topically unrelated candidates
  (key-term overlap), with a relaxed fallback so the bundle is not emptied.
- **Listing detection by link-text ratio**: a listing page's visible text is
  mostly anchor text; an article's is mostly prose. Chrome is removed before
  measuring.
- **Remove source descriptions/quotes** from the API and UI — auto-extracted
  excerpts were inaccurate and misrepresented sources.
- **Sharper assessment prompt**: evaluate specific claims against the
  evidence and assess loaded language/framing explicitly, instead of
  defaulting to 0; send the full extracted article body (bounded) and real
  source content.

## Consequences

- The oko.press article now yields its full ~19.6k-character body via the
  state-JSON layer, relevant independent sources (wprost, rmf24, polityka),
  and discriminating scores (manipulation high, misinformation low) that match
  a loaded opinion piece with accurate facts.
- Extraction generalizes across server-rendered (HTML), structured-data
  (JSON-LD), and client-rendered (state JSON) sites.
- Mirror/aggregator domains (e.g. znalezisko.pl republishing the same
  article) are not yet detected as non-independent; same-registrable-domain
  filtering is the current independence boundary.
