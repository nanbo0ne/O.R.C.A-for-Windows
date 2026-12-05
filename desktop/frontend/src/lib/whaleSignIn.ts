// One owner spans the start request, poll and completion callbacks.
let sequence = Date.now() * 1000;
export class WhaleSignInOwner {
  private current: string | null = null;
  get id(): string | null { return this.current; }
  begin(): string | null {
    if (this.current) return null;
    this.current = String(++sequence);
    return this.current;
  }
  owns(id: string): boolean { return this.current === id; }
  release(id: string): boolean {
    if (!this.owns(id)) return false;
    this.current = null;
    return true;
  }
  cancel(): string | null {
    const id = this.current;
    this.current = null;
    return id;
  }
}
