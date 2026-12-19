// All user-facing copy lives in this one content module.

export const content = {
  appTitle: "factcheck",
  appSubtitle: "Evidence-based assessment with traceable sources — not a claim of absolute truth.",
  formLabel: "Article URL",
  formPlaceholder: "https://example.com/article",
  submitButton: "Analyze article",
  submittingButton: "Submitting…",
  invalidUrl: "Enter a valid http(s) URL.",

  disclaimer:
    "This analysis reflects the article as it was available at the scan time shown. The article may have been modified, moved, or removed since then.",

  scannedAtLabel: "Scanned",
  attemptedAtLabel: "Last attempt",
  rescanAvailableAtLabel: "Rescan available at",
  rescanButton: "Rescan article",
  rescanningLabel: "Rescan in progress…",

  rejectionTitle: "This article could not be analyzed",
  rejectionExplain:
    "A rejection means no reliable assessment was produced; it is not evidence of misinformation. Ordinary resubmission returns this stored rejection. You can request reanalysis once the waiting period has elapsed.",

  blockedTitle: "This domain is blocked",
  blockedBody: "This domain is blocked by a security or access-policy decision and cannot be analyzed.",
  failedTitle: "Analysis failed",
  failedBody: "An infrastructure error occurred. This is not stored as a rejection; you can submit the URL again.",

  progressLabel: "Analysis progress",
  phaseLabels: {
    validating: "Validating URL",
    checking_reputation: "Checking domain reputation",
    checking_access_policy: "Checking access policy",
    classifying_page: "Classifying page",
    searching: "Searching for evidence",
    analyzing_sources: "Analyzing sources",
    synthesizing: "Synthesizing assessment",
    completed: "Completed",
    rejected: "Rejected",
    blocked: "Blocked",
    failed: "Failed",
  } as Record<string, string>,

  sourcesTitle: "Evidence sources",
  publisherReputationTitle: "Publisher reputation (separate from article scores)",
  contentChanged: "The article content changed since the previous scan.",

  scoresTitle: "Assessment",
  rationaleTitle: "Why this assessment",
  rationaleShowMore: "Show more",
  rationaleShowLess: "Show less",
  misinformationLabel: "Misinformation level",
  manipulationLabel: "Manipulation level",
  biasLabel: "Political tone",
  biasNotApplicable: "Not politically applicable",
  biasLabels: {
    "-2": "Far left",
    "-1": "Left",
    "0": "Center",
    "1": "Right",
    "2": "Far right",
  } as Record<string, string>,
  categoryLabel: "Category",

  scoreExplanations: {
    misinformation:
      "Severity and support for false, unsupported, partially true, or decontextualized claims (0–100).",
    manipulation:
      "Deceptive framing, selective omission, emotional manipulation, or manipulated media (0–100).",
    bias: "Interpretive metadata about article tone, not proof of truth or falsity.",
  },

  idleHint: "Paste an article URL to receive a cached result or start a new analysis.",
  errorGeneric: "Something went wrong. Please try again.",
} as const;
