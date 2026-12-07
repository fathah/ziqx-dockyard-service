import type { DomainHTTPSCheck } from "./api";

function key(scope: string, project: string, host: string) {
  return "dockyard.https." + JSON.stringify([scope, project, host]);
}

export function previousHttpsCheck(
  scope: string,
  project: string,
  host: string,
): DomainHTTPSCheck | undefined {
  try {
    const saved = JSON.parse(
      sessionStorage.getItem(key(scope, project, host)) || "null",
    );
    if (
      typeof saved?.state === "string" &&
      saved.checked_at * 1000 > Date.now() - 86400000
    )
      return saved;
  } catch {
    /* Storage is optional. */
  }
}

export function rememberHttpsCheck(
  scope: string,
  project: string,
  host: string,
  result: DomainHTTPSCheck,
) {
  try {
    sessionStorage.setItem(key(scope, project, host), JSON.stringify(result));
  } catch {
    /* Storage is optional. */
  }
}
