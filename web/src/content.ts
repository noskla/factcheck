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

  errorGeneric: "Something went wrong. Please try again.",

  // --- Accounts, sessions, 2FA, quotas (PLAN.md §9b) ---
  signIn: "Sign in",
  signOut: "Sign out",
  register: "Create account",
  account: "Account",
  accountTitle: "Your account",
  emailLabel: "Email",
  passwordLabel: "Password",
  confirmPasswordLabel: "Confirm password",
  newPasswordLabel: "New password",
  currentPasswordLabel: "Current password",
  loginTitle: "Sign in",
  registerTitle: "Create account",
  loginSubmit: "Sign in",
  registerSubmit: "Create account",
  noAccount: "No account yet? Create one",
  haveAccount: "Already have an account? Sign in",
  passwordMismatch: "Passwords do not match.",
  passwordHint: "At least 12 characters.",
  totpStepTitle: "Two-factor authentication",
  totpStepBody: "Enter the 6-digit code from your authenticator app, or one of your recovery codes.",
  totpCodeLabel: "Authentication code",
  totpSubmit: "Verify",
  backToLogin: "Back",
  quotaAnonymous: (used: number, limit: number) => `${used} of ${limit} free analyses used today`,
  quotaUser: (used: number, limit: number) => `${used} of ${limit} analyses used today`,
  quotaUnlimited: "Unlimited analyses",
  quotaResetsAt: (iso: string) => `Limit resets ${iso}`,
  rateLimitedTitle: "Daily analysis limit reached",
  rateLimitedBody: (limit: number, resetAt: string) =>
    `You have used all ${limit} analyses available today. The limit resets at ${resetAt}. Sign in for a higher limit or create a free account.`,
  roleLabel: "Role",
  roleNames: { anonymous: "Anonymous", normal: "Normal", unlimited: "Unlimited", admin: "Admin" } as Record<string, string>,
  securityTitle: "Security",
  totpStatusEnabled: "Two-factor authentication is enabled.",
  totpStatusDisabled: "Two-factor authentication is off.",
  totpSetupButton: "Set up two-factor authentication",
  totpDisableButton: "Disable two-factor authentication",
  totpSetupStepBody: "Add this secret to your authenticator app (or open the enrollment link), then enter the 6-digit code it shows.",
  totpSecretLabel: "Secret",
  totpLinkLabel: "Open enrollment link",
  totpEnableSubmit: "Enable",
  recoveryCodesTitle: "Save your recovery codes",
  recoveryCodesBody: "Each code works once if you lose your authenticator. They are shown only now — store them somewhere safe.",
  recoveryCodesDone: "I saved my codes",
  totpDisableHint: "Enter your account password or a current authentication code.",
  changePasswordTitle: "Change password",
  changePasswordSubmit: "Change password",
  passwordChanged: "Password changed. Other sessions were signed out.",
  adminTotpWarning: "Admin capabilities require two-factor authentication. Set it up below.",
  closeLabel: "Close",
  authErrorGeneric: "Authentication failed. Please try again.",
} as const;
