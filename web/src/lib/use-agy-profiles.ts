import { useCallback, useEffect, useReducer, useRef, useState } from "react";
import { loadAgyProfiles, type AgyProfilesResponse } from "./agy-profiles";
import { errorText } from "./api";

export function useAgyProfiles(mid: string, online: boolean) {
  const [revision, retry] = useReducer(value => value + 1, 0);
  const read = useRef(0);
  const write = useRef(0);
  const [snapshot, setSnapshot] = useState<{ mid: string; data?: AgyProfilesResponse; error?: string; loading?: boolean }>();
  useEffect(() => () => { write.current++; }, [mid]);
  const setData = useCallback((data: AgyProfilesResponse) => {
    read.current++;
    write.current++;
    setSnapshot({ mid, data });
    retry();
  }, [mid]);
  const mutate = async (update: () => Promise<AgyProfilesResponse>) => {
    const sequence = ++write.current;
    read.current++;
    const data = await update();
    if (sequence !== write.current) return false;
    setData(data);
    return true;
  };
  useEffect(() => {
    if (!mid || !online) return;
    const sequence = ++read.current;
    const controller = new AbortController();
    setSnapshot(previous => ({ mid, loading: true, data: previous?.mid === mid ? previous.data : undefined }));
    void loadAgyProfiles(mid, controller.signal).then(data => {
      if (!controller.signal.aborted && sequence === read.current) setSnapshot({ mid, data });
    }, error => {
      if (!controller.signal.aborted && sequence === read.current) setSnapshot(previous => ({ mid, data: previous?.data, error: errorText(error) }));
    });
    return () => controller.abort();
  }, [mid, online, revision]);
  return { ...(snapshot?.mid === mid ? snapshot : undefined), retry, mutate, setData };
}
