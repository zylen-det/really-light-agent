/** RLA may reuse a turn ID for thoughts and multiple text runs around tools.
 * Give each contiguous run its own stable UI identity without moving old rows. */
export class MessageSegments {
  private generation = 0;
  private readonly toolIds = new Set<string>();
  private readonly segments = new Map<string, { generation: number; id: string }>();
  private nextId = 0;

  reset() {
    this.generation = 0;
    this.toolIds.clear();
    this.segments.clear();
    this.nextId = 0;
  }

  tool(id: string) {
    if (!this.toolIds.has(id)) {
      this.toolIds.add(id);
      this.generation++;
    }
  }

  message(role: string, id: string): string {
    if (role === "user") return id;
    const key = JSON.stringify([role, id]);
    let segment = this.segments.get(key);
    if (!segment || segment.generation !== this.generation) {
      segment = { generation: this.generation, id: `segment:${this.nextId++}:${id}` };
      this.segments.set(key, segment);
    }
    return segment.id;
  }
}
