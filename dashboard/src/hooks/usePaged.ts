import { useEffect, useRef, useState } from "react";
import { ApiError } from "../api/client";
import type { Page } from "../api/types";
import { useResource } from "./useResource";

/** A list read page by page: the first page at once, the next ones on loadMore. Starts over when `key` changes. */
export function usePaged<T>(
  fetchPage: (cursor: string | undefined, signal?: AbortSignal) => Promise<{ data: T[]; page: Page }>,
  key: string,
) {
  const first = useResource((signal) => fetchPage(undefined, signal), key);
  const [more, setMore] = useState<{ rows: T[]; cursor: string | null } | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);
  const [moreError, setMoreError] = useState<ApiError | null>(null);
  const keyRef = useRef(key);
  useEffect(() => {
    keyRef.current = key;
    setMore(null);
    setMoreError(null);
    setLoadingMore(false);
  }, [key]);

  const cursor = more ? more.cursor : (first.data?.page.next_cursor ?? null);
  const loadMore = async () => {
    if (!cursor) return;
    setLoadingMore(true);
    setMoreError(null);
    try {
      const next = await fetchPage(cursor);
      if (keyRef.current !== key) return; // the list was changed meanwhile
      setMore((m) => ({ rows: [...(m?.rows ?? []), ...next.data], cursor: next.page.next_cursor ?? null }));
    } catch (e) {
      if (keyRef.current === key) setMoreError(e instanceof ApiError ? e : new ApiError(String(e), 0, "internal"));
    } finally {
      if (keyRef.current === key) setLoadingMore(false);
    }
  };
  return { ...first, rows: [...(first.data?.data ?? []), ...(more?.rows ?? [])], hasMore: cursor !== null, loadMore, loadingMore, moreError };
}
