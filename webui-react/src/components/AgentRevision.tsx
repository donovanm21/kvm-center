// The short stamp keeps the fleet table compact. Expose the full value
// without relying on hover or a link to a particular source repository.
export function AgentRevision({ revision }: { revision?: string }) {
  if (!revision) return <span style={{ color: 'var(--text-muted)' }}>Revision unavailable</span>;

  return (
    <details style={{ minWidth: 0, whiteSpace: 'normal' }}>
      <summary style={{ cursor: 'pointer' }}>Revision <code>{revision.slice(0, 12)}</code></summary>
      <code style={{ display: 'block', overflowWrap: 'anywhere', userSelect: 'all' }}>{revision}</code>
    </details>
  );
}
