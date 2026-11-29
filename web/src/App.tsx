import { DirectionProvider } from "@base-ui/react/direction-provider";
import { useEffect } from "react";
import { Outlet, ScrollRestoration } from "react-router-dom";
import { useInstance } from "./contexts/InstanceContext";
import { TimelineViewProvider } from "./contexts/ViewContext";
import useNavigateTo from "./hooks/useNavigateTo";
import { useUserLocale } from "./hooks/useUserLocale";
import { useUserTheme } from "./hooks/useUserTheme";
import { composeModuleTitle } from "./lib/module-title";
import { toBasenameAwareUrl } from "./utils/base-path";
import { cleanupExpiredOAuthState } from "./utils/oauth";

const App = () => {
  const navigateTo = useNavigateTo();
  const { profile: instanceProfile, profileLoaded, generalSetting: instanceGeneralSetting } = useInstance();

  // Apply user preferences reactively
  const direction = useUserLocale();
  useUserTheme();

  // Clean up expired OAuth states on app initialization
  useEffect(() => {
    cleanupExpiredOAuthState();
  }, []);

  // Redirect to sign up page if the instance needs initial setup (no users yet).
  // needsSetup is used instead of a missing admin so an instance that has lost its
  // admins isn't mistaken for a fresh install (which would create a normal user).
  // Guard with profileLoaded so a fetch failure doesn't incorrectly trigger the redirect.
  useEffect(() => {
    if (profileLoaded && instanceProfile.needsSetup) {
      navigateTo("/auth/signup");
    }
  }, [profileLoaded, instanceProfile.needsSetup, navigateTo]);

  useEffect(() => {
    if (instanceGeneralSetting.additionalStyle) {
      const styleEl = document.createElement("style");
      styleEl.innerHTML = instanceGeneralSetting.additionalStyle;
      styleEl.setAttribute("type", "text/css");
      document.body.insertAdjacentElement("beforeend", styleEl);
    }
  }, [instanceGeneralSetting.additionalStyle]);

  useEffect(() => {
    if (instanceGeneralSetting.additionalScript) {
      const scriptEl = document.createElement("script");
      scriptEl.innerHTML = instanceGeneralSetting.additionalScript;
      document.head.appendChild(scriptEl);
    }
  }, [instanceGeneralSetting.additionalScript]);

  // Dynamic update metadata with customized profile
  useEffect(() => {
    // The tab title is the server name under the instance's umbrella (see
    // System -> Basic -> Umbrella): several modules on one host read as one
    // product, and a blank umbrella leaves the name exactly as typed.
    //
    // It is set even with NO custom profile, because the umbrella is the only
    // thing configured on such an instance and a tab that stayed on the static
    // `<title>Memos</title>` would be the one place the umbrella did not apply.
    document.title = composeModuleTitle(instanceGeneralSetting.umbrellaName, instanceGeneralSetting.customProfile?.title, "Memos");

    if (!instanceGeneralSetting.customProfile) {
      return;
    }

    const link = document.querySelector("link[rel~='icon']") as HTMLLinkElement;
    // The favicon override runs against the document origin, not the SPA's
    // router basename; on a sub-path mount the bare `/logo.webp` would
    // resolve to the static site's root and 404. `toBasenameAwareUrl`
    // prepends the basename for relative paths and passes absolute URLs
    // (https:, data:, //host/...) through unchanged.
    link.href = toBasenameAwareUrl(instanceGeneralSetting.customProfile.logoUrl || "/logo.webp");
  }, [instanceGeneralSetting.customProfile, instanceGeneralSetting.umbrellaName]);

  return (
    <DirectionProvider direction={direction}>
      <TimelineViewProvider>
        <Outlet />
      </TimelineViewProvider>
      <ScrollRestoration />
    </DirectionProvider>
  );
};

export default App;
