import { lazy, Suspense, type ComponentType } from "react";
import { LoadError, Loading } from "../components/ui";

const RELOADED = "marquire.reloaded";

// A screen whose code is fetched when it is first shown. After an upgrade a page that is still open
// asks for files that are gone: loading it again gets the new ones. Once only, or a file that
// cannot be had would reload for ever.
export function screen<P extends object>(load: () => Promise<ComponentType<P>>, reload = () => location.reload()): ComponentType<P> {
  const Page = lazy(async (): Promise<{ default: ComponentType<P> }> => {
    try {
      const page = await load();
      sessionStorage.removeItem(RELOADED);
      return { default: page };
    } catch (e) {
      if (!sessionStorage.getItem(RELOADED)) {
        sessionStorage.setItem(RELOADED, "1");
        reload();
        return { default: Loading };
      }

      return { default: () => <LoadError error={e instanceof Error ? e : new Error(String(e))} /> };
    }
  });
  return (props) => <Suspense fallback={<Loading />}><Page {...props} /></Suspense>;
}
