import { useCallback, useEffect, useLayoutEffect, useMemo, useState } from "react";
import type { ReactNode } from "react";
import { AuthContext } from "./authContext";
import { createOAuth2ProxyAuthSource } from "./oauth2ProxyAuthSource";
import { onSessionAuthentication, type ControllerSessionStatus } from "@/api/sessionAuthentication";
import { clearReauthenticationAttempt, startReauthentication } from "./reauthenticate";
import { EXPIRED, UNSECURED } from "./types";
import type { AuthResult, AuthSource } from "./types";

interface AuthProviderProps {
  /** Defaults to oauth2-proxy. Swap here to move to a backend `/api/me`. */
  source?: AuthSource;
  children: ReactNode;
}

export function AuthProvider({ source, children }: AuthProviderProps) {
  const authSource = useMemo(
    () => source ?? createOAuth2ProxyAuthSource(),
    [source],
  );

  // Starts `unsecured`, which is both the safe default and the correct answer
  // for the overwhelmingly common local case, so nothing has to special-case
  // the window before the first resolution lands.
  const [result, setResult] = useState<AuthResult>(UNSECURED);
  const [isResolving, setResolving] = useState(true);
  const [reloadToken, setReloadToken] = useState(0);
  const [controllerSession, setControllerSession] = useState<ControllerSessionStatus>();

  // The proxy can identify the user even when the controller rejects the forwarded token.
  const session = controllerSession === "rejected" && result.status === "authenticated" ? EXPIRED : result;

  // Flipped here rather than inside the effect: the effect's job is to start
  // the request, and re-entering the resolving state is something the caller
  // does, not something the render does.
  const refresh = useCallback(() => {
    setResolving(true);
    setReloadToken((n) => n + 1);
  }, []);

  useLayoutEffect(() => onSessionAuthentication((status) => {
    setControllerSession(status);
    if (status === "accepted") refresh();
  }), [refresh]);

  useEffect(() => {
    // Stale results are discarded with a flag rather than by aborting the
    // request. StrictMode mounts, unmounts and remounts in development, so an
    // abort on cleanup cancels the first probe every time — and the browser
    // logs each cancelled request as `net::ERR_FAILED`, a console error for
    // something that is not a failure. One small GET is cheaper than that
    // noise, and cheaper than the flaky test it caused.
    let active = true;

    void authSource.resolve().then((next) => {
      // `resolve` never rejects, so there is no error branch to handle — an
      // unreachable source has already been reported as `unsecured`.
      if (!active) return;
      setResult(next);
      setResolving(false);
    });

    return () => {
      active = false;
    };
  }, [authSource, reloadToken]);

  useEffect(() => {
    if (isResolving) return;
    if (session.status === "expired") startReauthentication();
    if (session.status === "authenticated" && controllerSession === "accepted") {
      clearReauthenticationAttempt();
    }
  }, [isResolving, session.status, controllerSession]);

  const value = useMemo(
    () => ({ ...session, isResolving, refresh }),
    [session, isResolving, refresh],
  );

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}
