// Unlike the embedded address bar, this hand-off never infers a scheme or searches.
export function externalBrowserUrl(input: string): string | null {
  const value = input.trim();
  if (!/^https?:\/\/[^/?#]/i.test(value) || /[\s\\\x00-\x1f\x7f]/.test(value)) return null;
  try {
    const url = new URL(value);
    if (url.username || url.password) return null;
    // Require a dotted DNS name, excluding IP literals (including alternate
    // IPv4 spellings normalized by URL), single-label hosts and local suffixes.
    const host = url.hostname.replace(/\.$/, "");
    const labels = host.split(".");
    if (host.length > 253 || labels.length < 2 || labels.some(label => !/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label))) return null;
    if (/\.(?:\d+|localhost|local|localdomain|lan|internal|intranet|corp|home|arpa)$/.test(host)) return null;
    return url.href;
  } catch {
    return null;
  }
}
