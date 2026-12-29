/**
 * Process-local serialization and clear-fence barrier shared between `NativeFormSync`
 * and `PersonaFormAbility` without pulling ArkUI/Wire/RDB dependencies into FormKit.
 */
export class WidgetDeliveryQueue {
  private tail: Promise<boolean> = Promise.resolve(true);
  private seq: number = 0;
  private clearSeq: number = 0;
  private mutationSeq: number = 0;

  currentSeq(): number {
    return this.seq;
  }

  nextSeq(): number {
    return ++this.seq;
  }

  markClear(seq: number): void {
    if (seq > this.clearSeq) this.clearSeq = seq;
  }

  clearedSince(seq: number): boolean {
    return this.clearSeq > seq;
  }

  mutationEpoch(): number {
    return this.mutationSeq;
  }

  markExternalMutation(): void {
    this.mutationSeq++;
  }

  enqueue(work: () => Promise<boolean>): Promise<boolean> {
    const next = this.tail.then(work, work);
    this.tail = next.catch((): boolean => false);
    return next;
  }
}

export const widgetDeliveryQueue: WidgetDeliveryQueue = new WidgetDeliveryQueue();
