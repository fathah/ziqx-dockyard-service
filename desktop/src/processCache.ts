import type { ProcessSnapshot } from "./types";

// One entry per unlocked server session. Both rankings share a sample, even
// when the dialog closes and reopens while a request is still in flight.
export function createProcessCache(read: () => Promise<ProcessSnapshot>) {
  let last: ProcessSnapshot | undefined;
  let pending: Promise<ProcessSnapshot> | undefined;
  return {
    current: () => last,
    refresh() {
      if (!pending) {
        pending = read()
          .then((snapshot) => {
            last = snapshot;
            return snapshot;
          })
          .finally(() => {
            pending = undefined;
          });
      }
      return pending;
    },
  };
}

export type ProcessCache = ReturnType<typeof createProcessCache>;
