import type { ReactNode } from "react";
import { Link } from "react-router";
import { useSession } from "../auth/session";
import { Flash } from "./flash";

const REPO = "https://github.com/harehare/marquire";

// The status page to send people to: one hosted elsewhere if the operator named one (it stays
// up when this service does not), else the console's own.
export function StatusLink({ children }: { children: ReactNode }) {
  const { config } = useSession();
  return config.status_url ? <a href={config.status_url} rel="noreferrer">{children}</a> : <Link to="/status">{children}</Link>;
}

export function SiteFooter() {
  const { config } = useSession();
  return (
    <footer className="foot">
      <span>Marquire{config.version ? " " + config.version : ""}</span>
      <a href={REPO + "/blob/main/docs/books/src/index.md"} rel="noreferrer">Documentation</a>
      <a href={REPO} rel="noreferrer">GitHub</a>
    </footer>
  );
}

export const Brand = ({ children = "Marquire" }: { children?: ReactNode }) => (
  <div className="brand"><img src="/logo.svg" alt="" />{children}</div>
);

// The frame of the screens people see before they sign in.
export function AuthFrame({ children, wide, brand }: { children: ReactNode; wide?: boolean; brand?: string }) {
  return <main className={wide ? "auth wide" : "auth"}><h1 className="auth-title"><Brand>{brand}</Brand></h1><Flash />{children}</main>;
}
