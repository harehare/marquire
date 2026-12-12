import { useMe, useSession } from "../auth/session";
import { PageHead, useTitle } from "../components/ui";
import { MfaSection } from "./account";
import { YourOrganizations } from "./organization";

// What a person sees in an organization that requires a second factor they have not set up: the
// setup, and the way to their other organizations.
export function MfaGate({ onDone }: { onDone: () => void }) {
  useTitle("Set up MFA");
  const me = useMe();
  const { logout } = useSession();
  return (
    <main className="gate">
      <PageHead title="Set up multi-factor authentication" />
      <div className="card">
        <p><strong>{me.org.name}</strong> requires it of its members.</p>
        <div className="toolbar">
          {me.mfa_enabled && <button className="primary" type="button" onClick={onDone}>Continue</button>}
          <button className="secondary" type="button" onClick={() => void logout()}>Log out</button>
        </div>
      </div>
      <MfaSection />
      <YourOrganizations current={me.org.id} />
    </main>
  );
}
