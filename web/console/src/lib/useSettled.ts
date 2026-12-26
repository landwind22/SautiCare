import { useEffect, useState } from "react";

/** False until `key` has stayed the same for `ms`. An empty key is always settled. */
export function useSettled(key: string, ms: number): boolean {
  const [settled, setSettled] = useState("");
  useEffect(() => {
    const timer = setTimeout(() => setSettled(key), ms);
    return () => clearTimeout(timer);
  }, [key, ms]);
  return key === "" || settled === key;
}
