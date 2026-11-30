import { createContext, type ReactNode, useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";
import { ApiError, UNAUTHORIZED_EVENT } from "../api/client";
import { api, type Me } from "../api/extraction";

type Status = "loading" | "anonymous" | "authenticated";

interface AuthState {
  status: Status;
  me: Me | null;
  /** Set when a signed-in session stopped working (expired or signed out elsewhere). */
  expired: boolean;
  /** Set when the auth check itself failed (API unreachable), not a missing session. */
  checkError: ApiError | null;
  login: (email: string, password: string) => Promise<void>;
  logout: () => Promise<void>;
  /** Forget the local session after the account was deleted (the server already ended it). */
  forget: () => void;
  recheck: () => void;
}

const AuthContext = createContext<AuthState | null>(null);

export function AuthProvider({ children }: { children: ReactNode }) {
  const [status, setStatus] = useState<Status>("loading");
  const [me, setMe] = useState<Me | null>(null);
  const [expired, setExpired] = useState(false);
  const [checkError, setCheckError] = useState<ApiError | null>(null);
  const [nonce, setNonce] = useState(0);
  const statusRef = useRef<Status>("loading");
  statusRef.current = status;

  useEffect(() => {
    const ctrl = new AbortController();
    api
      .me(ctrl.signal)
      .then((m) => {
        setMe(m);
        setStatus("authenticated");
        setCheckError(null);
      })
      .catch((e: unknown) => {
        if (ctrl.signal.aborted) return;
        setMe(null);
        setStatus("anonymous");
        setCheckError(e instanceof ApiError && e.status !== 401 ? e : null);
      });
    return () => ctrl.abort();
  }, [nonce]);

  // Any 401 from an extraction call means the session is gone.
  useEffect(() => {
    const on = () => {
      if (statusRef.current === "authenticated") setExpired(true);
      setStatus("anonymous");
      setMe(null);
    };
    window.addEventListener(UNAUTHORIZED_EVENT, on);
    return () => window.removeEventListener(UNAUTHORIZED_EVENT, on);
  }, []);

  const login = useCallback(async (email: string, password: string) => {
    await api.login(email, password);
    const m = await api.me();
    setMe(m);
    setExpired(false);
    setCheckError(null);
    setStatus("authenticated");
  }, []);

  const logout = useCallback(async () => {
    try {
      await api.logout();
    } finally {
      setMe(null);
      setExpired(false);
      setStatus("anonymous");
    }
  }, []);

  const forget = useCallback(() => {
    setMe(null);
    setExpired(false);
    setStatus("anonymous");
  }, []);

  const recheck = useCallback(() => setNonce((n) => n + 1), []);

  const value = useMemo(
    () => ({ status, me, expired, checkError, login, logout, forget, recheck }),
    [status, me, expired, checkError, login, logout, forget, recheck],
  );
  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth(): AuthState {
  const a = useContext(AuthContext);
  if (!a) throw new Error("useAuth outside AuthProvider");
  return a;
}
