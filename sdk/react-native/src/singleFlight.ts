/**
 * Runs jobs one at a time, in arrival order (`SingleFlight`).
 *
 * Every `GGIDClient` built from one constructor shares this object, so a
 * hundred simultaneous `validSession()` calls produce one token refresh
 * instead of a hundred - which would rotate the refresh token under the
 * other ninety-nine. Waiting callers re-read the store and find the fresh
 * session.
 */
export class SingleFlight {
  private tail: Promise<unknown> = Promise.resolve();

  run<T>(work: () => Promise<T>): Promise<T> {
    // Read the predecessor, start the job and publish it as the new tail in
    // ONE synchronous section, so two callers can never both see no predecessor.
    const previous = this.tail;
    const started = previous.then(work, work);
    this.tail = started.catch(() => undefined);
    return started;
  }
}
