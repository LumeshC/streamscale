import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError } from "../api/client";

export interface ResourceState<T> {
  data: T | undefined;
  error: ApiError | undefined;
  loading: boolean;
  refreshing: boolean;
  reload: () => void;
}

/**
 * Fetch a resource on mount and when `key` changes; then poll while
 * `nextDelay(data)` returns a number of milliseconds (null = stop, e.g. a job
 * reached a terminal state). Polling pauses while the tab is hidden and resumes
 * (with an immediate refresh) when it becomes visible. Keeps the last good data
 * on errors; aborts in-flight requests on change and unmount. When only `part` changes (a period of
 * the same thing), the old data stays until the new is there, so the controls keep their focus.
 */
export function useResource<T>(
  fetcher: (signal: AbortSignal) => Promise<T>,
  key: string,
  nextDelay?: (data: T | undefined, polls: number) => number | null,
  part = "",
): ResourceState<T> {
  const [data, setData] = useState<T>();
  const [error, setError] = useState<ApiError>();
  const [inFlight, setInFlight] = useState(false);
  const fetcherRef = useRef(fetcher);
  fetcherRef.current = fetcher;
  const delayRef = useRef(nextDelay);
  delayRef.current = nextDelay;
  const ctrlRef = useRef<AbortController | null>(null);
  const timerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const pollsRef = useRef(0);
  const dataRef = useRef<T | undefined>(undefined);
  const keyRef = useRef(key);

  const run = useCallback(async () => {
    clearTimeout(timerRef.current);
    ctrlRef.current?.abort();
    const ctrl = new AbortController();
    ctrlRef.current = ctrl;
    setInFlight(true);
    let next: T | undefined = dataRef.current;
    try {
      next = await fetcherRef.current(ctrl.signal);
      if (ctrl.signal.aborted) return;
      dataRef.current = next;
      setData(next);
      setError(undefined);
    } catch (e) {
      if (ctrl.signal.aborted) return;
      setError(e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));
    } finally {
      if (ctrlRef.current === ctrl) setInFlight(false);
    }
    if (ctrl.signal.aborted) return;
    const d = delayRef.current?.(next, pollsRef.current++);
    if (d != null && !document.hidden) timerRef.current = setTimeout(() => void run(), d);
  }, []);

  useEffect(() => {
    pollsRef.current = 0;
    if (keyRef.current !== key) {
      keyRef.current = key;
      dataRef.current = undefined;
      setData(undefined);
      setError(undefined);
    }
    void run();
  }, [run, key, part]);

  useEffect(() => {
    const onVis = () => {
      if (document.hidden) clearTimeout(timerRef.current);
      else if (delayRef.current?.(dataRef.current, pollsRef.current) != null) void run();
    };
    document.addEventListener("visibilitychange", onVis);
    return () => document.removeEventListener("visibilitychange", onVis);
  }, [run]);

  useEffect(
    () => () => {
      clearTimeout(timerRef.current);
      ctrlRef.current?.abort();
    },
    [],
  );

  return {
    data,
    error,
    loading: data === undefined && error === undefined,
    refreshing: inFlight && data !== undefined,
    reload: () => void run(),
  };
}

/** 2 s for the first 10 polls, then 5 s, then 10 s (spec: back off, stop when terminal). */
export function backoffDelay(polls: number): number {
  if (polls < 10) return 2000;
  if (polls < 30) return 5000;
  return 10000;
}
