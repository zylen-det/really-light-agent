/** Reconcile optimistic user messages with RLA's two full-text echoes.
 * RLA emits both turnId and turnId:user for the same submitted message. */
export class UserEchoes {
  private pending = new Map<string, number>();
  private turns = new Map<string, string>();

  add(text: string) { this.pending.set(text, (this.pending.get(text) ?? 0) + 1); }
  remove(text: string) {
    const count = this.pending.get(text) ?? 0;
    if (count <= 1) this.pending.delete(text);
    else this.pending.set(text, count - 1);
  }
  reset() { this.pending.clear(); this.turns.clear(); }

  suppress(id: string, text: string): boolean {
    if (!text) return false;
    const turn = id.endsWith(":user") ? id.slice(0, -5) : id;
    if (this.turns.get(turn) === text) return true;
    if (!this.pending.has(text)) return false;
    this.remove(text);
    this.turns.set(turn, text);
    return true;
  }
}
