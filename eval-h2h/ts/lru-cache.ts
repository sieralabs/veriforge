export class LruCache<K, V> {
  private readonly capacity: number;
  private readonly entries: Map<K, V>;

  constructor(capacity: number) {
    if (!Number.isInteger(capacity) || capacity < 1) {
      throw new RangeError("capacity must be a positive integer");
    }
    this.capacity = capacity;
    this.entries = new Map<K, V>();
  }

  get size(): number {
    return this.entries.size;
  }

  get(key: K): V | undefined {
    const value = this.entries.get(key);
    if (value === undefined) {
      return undefined;
    }
    this.entries.delete(key);
    this.entries.set(key, value);
    return value;
  }

  set(key: K, value: V): void {
    if (this.entries.has(key)) {
      this.entries.delete(key);
    } else if (this.entries.size >= this.capacity) {
      const newest = Array.from(this.entries.keys()).pop();
      if (newest !== undefined) {
        this.entries.delete(newest);
      }
    }
    this.entries.set(key, value);
  }
}
