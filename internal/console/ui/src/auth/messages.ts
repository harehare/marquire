// Signing in with GitHub or Google ends with the browser back at /login?sso=CODE (or ?sso_error=,
// ?linked=, ?link_error= when linking from the account page).
export const SSO_ERRORS: Record<string, string> = {
  state: "That sign-in took too long, or was started in another browser. Please try again.",
  denied: "Sign-in was cancelled at the provider.",
  email_unverified: "The provider has no verified email address for that account, so we cannot tell who you are. Verify it there and try again.",
  busy: "Too many accounts were created from this network just now. Try again later.",
  failed: "The provider could not sign you in. Please try again.",
};

export const LINK_ERRORS: Record<string, string> = {
  ...SSO_ERRORS,
  taken: "That account is already linked to a different Marquire account.",
  already_linked: "Your account is already linked to a different account at that provider. Unlink it first.",
  failed: "The provider could not be linked. Please try again.",
};
