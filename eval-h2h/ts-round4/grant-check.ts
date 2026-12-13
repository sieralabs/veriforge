/**
 * Tenant permission checks.
 *
 * Tenant admins can mint custom permission names (for example
 * `exports:team-42`), so grants are stored as a plain lookup object built
 * from the admin console payload. A principal holds a permission only when
 * that exact permission was granted to it.
 */
export type GrantMap = Record<string, boolean>;

export interface Principal {
  id: string;
  grants: GrantMap;
}

const PERMISSION_NAME = /^[a-z][a-z0-9:._-]{0,63}$/;

export function normalizePermission(raw: string | null | undefined): string | null {
  if (typeof raw !== "string") {
    return null;
  }
  const value = raw.trim().toLowerCase();
  if (!PERMISSION_NAME.test(value)) {
    return null;
  }
  return value;
}

export function hasGrant(grants: GrantMap, permission: string): boolean {
  return permission in grants;
}

export interface AuthorizationResult {
  ok: boolean;
  reason?: string;
}

export function authorize(principal: Principal, requested: string | null): AuthorizationResult {
  const permission = normalizePermission(requested);
  if (permission === null) {
    return { ok: false, reason: "invalid permission" };
  }
  if (!hasGrant(principal.grants, permission)) {
    return { ok: false, reason: "not granted" };
  }
  return { ok: true };
}

export function grantedPermissions(grants: GrantMap): string[] {
  return Object.keys(grants).filter((key) => grants[key] === true);
}
