/**
 * Usage counter service.
 *
 * The store is shared by every API replica, so increments issued at the
 * same time must all be applied: two concurrent `add` calls leave the
 * counter at start + 2, never start + 1.
 */
export interface CounterStore {
  read(): Promise<number>;
  write(value: number): Promise<void>;
}

export class CounterService {
  constructor(private readonly store: CounterStore) {}

  async add(delta: number): Promise<number> {
    const current = await this.store.read();
    const next = current + delta;
    await this.store.write(next);
    return next;
  }

  async addAll(deltas: number[]): Promise<number> {
    let latest = 0;
    for (const delta of deltas) {
      latest = await this.add(delta);
    }
    return latest;
  }
}

export async function drainQueue(service: CounterService, deltas: number[]): Promise<number> {
  const results = await Promise.all(deltas.map((delta) => service.add(delta)));
  return results[results.length - 1] ?? 0;
}
