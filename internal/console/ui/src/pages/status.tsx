import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router";
import { api, sessionStore } from "../api/client";
import type { Status } from "../api/types";
import { AuthFrame } from "../components/chrome";
import { useTitle } from "../components/ui";
import { fmt } from "../lib/format";

const STATUS_TEXT: Record<string, string> = { operational: "All systems operational", degraded: "Some systems are degraded", outage: "Service disruption" };

// The public status page: no sign-in, no tenant data. It refreshes itself every 30 seconds.
export function StatusPage() {
  useTitle("Status");
  const st = useQuery({ queryKey: ["status"], queryFn: () => api<Status>("GET", "/status"), refetchInterval: 30000, retry: false });
  const signedIn = sessionStore.id !== null;

  return (
    <AuthFrame wide brand="Marquire status">
      {st.data && (
        <>
          <div className={"card status " + st.data.status} role="status"><h2 className="flush">{STATUS_TEXT[st.data.status] || st.data.status}</h2></div>
          <div className="card">
            <table>
              <tbody>
                {st.data.components.map((c) => (
                  <tr key={c.name}><td>{c.name}</td><td><span className={"badge " + c.status}>{c.status}</span></td><td className="muted">{c.detail || ""}</td></tr>
                ))}
              </tbody>
            </table>
          </div>
          <p className="muted">{`Updated ${fmt(st.data.update_time)}. This page refreshes every 30 seconds.`}</p>
        </>
      )}
      {st.isError && (
        <div className="card status outage" role="alert">
          <h2 className="flush">Cannot reach the service</h2>
          <p className="muted flush">The status could not be loaded. The service may be down.</p>
        </div>
      )}
      <p className="muted"><Link to={signedIn ? "/databases" : "/login"}>{signedIn ? "Back to the console" : "Log in"}</Link></p>
    </AuthFrame>
  );
}
