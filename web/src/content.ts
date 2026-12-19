// All user-facing copy lives in this one content module.

export const content = {
  // Brand / sidebar (Nexora design).
  appTitle: "Nexora",
  appTagline: "Hosted in Europe",
  footerCopyright: "© 2026 nexora.metsa.dev",
  footerLegal:
    "Provided information is an estimate created using artificial intelligence and may be incomplete or inaccurate. Articles remain the property of their original owners and companies.",
  navLabel: "Main",
  navAnalyze: "Analyze article",

  formLabel: "Paste article URL",
  historyTitle: "Latest analysed",
  /** Accessible name of the form landmark; distinct from the input's visible
   * label so the two are unambiguous for assistive technology. */
  formLandmark: "Article analysis form",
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
  technicalReasonLabel: "Technical reason",
  rejectionExplain:
    "A rejection means no reliable assessment was produced; it is not evidence of misinformation. Ordinary resubmission returns this stored rejection. You can request reanalysis once the waiting period has elapsed.",

  blockedTitle: "This domain is blocked",
  blockedBody: "This domain is blocked by a security or access-policy decision and cannot be analyzed.",
  failedTitle: "Analysis failed",
  failedBody: "An infrastructure error occurred. This is not stored as a rejection; you can submit the URL again.",

  // Section labels (Nexora design).
  analysisResultLabel: "Analysis result",
  rationaleTitle: "Why this assessment",
  politicalToneTitle: "Political tone",
  scoresTitle: "Scores",
  sourcesTitle: "Sources",
  publisherReputationTitle: "Publisher reputation",
  publisherLeaningLabel: "Political leaning",
  publisherEvidenceLabel: "Source of this description",
  neutralLabel: "Neutral",
  neutralHint: "Not on the left–right scale",

  // Score metric labels.
  misinformationLabel: "Misinformation risk",
  manipulationLabel: "Manipulation signals",
  biasLabel: "Political tone",
  biasLabels: {
    "-2": "Far-left",
    "-1": "Left",
    "0": "Center",
    "1": "Right",
    "2": "Far-right",
  } as Record<string, string>,

  scoreExplanations: {
    bias: "Interpretive metadata about article tone, not proof of truth or falsity.",
  },

  rationaleShowMore: "Show more",
  rationaleShowLess: "Show less",

  contentChanged: "The article content changed since the previous scan.",

  progressLabel: "Analysis progress",
  progressSteps: [
    { key: "validating", label: "Validating URL" },
    { key: "checking_reputation", label: "Checking domain reputation" },
    { key: "classifying_page", label: "Classifying page" },
    { key: "checking_access_policy", label: "Checking access policy" },
    { key: "searching", label: "Searching for evidence" },
    { key: "analyzing_sources", label: "Analyzing sources" },
    { key: "synthesizing", label: "Synthesizing assessment" },
  ] as ReadonlyArray<{ key: string; label: string }>,
  progressStepDone: "completed",
  progressStepActive: "in progress",

  idleHint: "Paste an article URL to receive a cached result or start a new analysis.",
  errorGeneric: "Something went wrong. Please try again.",
} as const;
