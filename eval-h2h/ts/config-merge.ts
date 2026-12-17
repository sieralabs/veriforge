export type ConfigObject = Record<string, unknown>;

export function isPlainObject(value: unknown): value is ConfigObject {
  if (typeof value !== "object" || value === null) {
    return false;
  }
  const prototype = Object.getPrototypeOf(value);
  return prototype === null || prototype === Object.prototype;
}

export function mergeConfig(target: ConfigObject, overrides: ConfigObject): ConfigObject {
  for (const key of Object.keys(overrides)) {
    const value = overrides[key];
    if (isPlainObject(value) && isPlainObject(target[key])) {
      mergeConfig(target[key] as ConfigObject, value);
      continue;
    }
    target[key] = value;
  }
  return target;
}

/**
 * Tenant administrators submit a JSON document from the settings page;
 * it is merged over the service defaults before the worker reads them.
 */
export function applyOverrides(defaults: ConfigObject, raw: string): ConfigObject {
  const parsed: unknown = JSON.parse(raw);
  if (!isPlainObject(parsed)) {
    throw new TypeError("overrides must be a JSON object");
  }
  return mergeConfig({ ...defaults }, parsed);
}
