// What the address said when the page loaded: a provider sign-in or link finishing. It is read
// once, before React renders, and taken out of the address so it is never kept in history (the
// sign-in code is single-use).
const q = new URLSearchParams(location.search);

export const bootParams = {
  sso: q.get("sso"),
  ssoError: q.get("sso_error"),
  linked: q.get("linked"),
  linkError: q.get("link_error"),
  // /login?sso_org=ID: an organization's own sign-in page. It goes straight to its provider.
  ssoOrg: q.get("sso_org"),
};

if (Object.values(bootParams).some((v) => v !== null)) history.replaceState(null, "", location.pathname);
