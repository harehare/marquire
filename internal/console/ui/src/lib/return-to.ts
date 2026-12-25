// Signing in may leave the page (a provider) or go through signing up. These addresses are for
// afterwards, so they are remembered until the person is in.
const KEY = "marquire.return";
const PATHS = ["/authorize", "/invite"];

const pathOf = (to: string) => to.split(/[?#]/)[0];

export const returnTo = {
  get(): string | null { return sessionStorage.getItem(KEY); },
  remember(to: string) { if (PATHS.includes(pathOf(to))) sessionStorage.setItem(KEY, to); },
  clear() { sessionStorage.removeItem(KEY); },
  isAt: (to: string, pathname: string) => pathOf(to) === pathname,
  // The token of the invitation someone is signing in for.
  invitation(): string { const to = this.get(); return to && pathOf(to) === "/invite" ? to.split("#")[1] || "" : ""; },
};
