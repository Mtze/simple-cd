// The roles a user lacks in the role group they are closest to. The server
// decides permissions; this only explains them. The platform-admin group is
// skipped, since "become a platform admin" is never the useful advice.
export function missingRoles(groups: string[][], roles: string[]): string[] {
  let best: string[] | undefined;
  for (const g of groups) {
    if (g.includes('platform-admin')) continue;
    const missing = g.filter((r) => !roles.includes(r));
    if (!best || missing.length < best.length) best = missing;
  }
  return best ?? [];
}
