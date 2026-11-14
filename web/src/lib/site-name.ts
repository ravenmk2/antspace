export const DEFAULT_SITE_NAME = "ANTSPACE";

export function resolveSiteName(name?: string) {
  return name?.trim() || DEFAULT_SITE_NAME;
}
