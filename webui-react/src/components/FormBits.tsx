import { Children, cloneElement, isValidElement, useId } from 'react';
import type { CSSProperties, ReactElement, ReactNode, InputHTMLAttributes, TextareaHTMLAttributes, SelectHTMLAttributes } from 'react';

/**
 * Tiny form primitives used across the Settings modals. Extracted to
 * cut the three tab components down to their actual logic instead of
 * drowning them in inline style props.
 */

/**
 * A labelled field. A single input, select or textarea is tied to the label
 * and the hint. Anything else (a check list, buttons, several inputs) becomes
 * a group with that name; its inputs need a name of their own.
 */
export function Field({ label, hint, children }: { label: string; hint?: string; children: ReactNode }) {
  const id = useId();
  const labelID = `${id}-label`, hintID = hint ? `${id}-hint` : undefined;
  const items = Children.toArray(children);
  const control = items.length === 1 && isValidElement(items[0]) && CONTROLS.includes(items[0].type)
    ? items[0] as ReactElement<{ id?: string; 'aria-describedby'?: string }>
    : null;
  return (
    <div style={{ marginTop: 10 }} {...(control ? {} : { role: 'group', 'aria-labelledby': labelID, 'aria-describedby': hintID })}>
      {control
        ? <label htmlFor={id} style={labelStyle}>{label}</label>
        : <div id={labelID} style={labelStyle}>{label}</div>}
      {control ? cloneElement(control, { id, 'aria-describedby': hintID }) : children}
      {hint && <div id={hintID} style={{ fontSize: 11, color: 'var(--text-faded)', marginTop: 4 }}>{hint}</div>}
    </div>
  );
}

export const TextInput = (props: InputHTMLAttributes<HTMLInputElement>) => (
  <input {...props} style={{ ...inputStyle, ...(props.style ?? {}) }} />
);

export const TextArea = (props: TextareaHTMLAttributes<HTMLTextAreaElement>) => (
  <textarea {...props} style={{ ...inputStyle, height: 'auto', minHeight: 80, padding: '8px 12px', ...(props.style ?? {}) }} />
);

export const Select = (props: SelectHTMLAttributes<HTMLSelectElement>) => (
  <select {...props} style={{ ...inputStyle, ...(props.style ?? {}) }} />
);

const CONTROLS: unknown[] = ['input', 'select', 'textarea', TextInput, TextArea, Select];

/**
 * Text for a CheckList without items. "None exist" is only true after a
 * successful answer.
 */
export function emptyChoices(query: { data: unknown; error: unknown }, what: string, none: string): string {
  if (query.data !== undefined) return none;
  return query.error
    ? `The list of ${what} failed to load, so it cannot be changed here now. The current selection is kept.`
    : `Loading ${what}…`;
}

export function CheckList({
  items,
  selected,
  onToggle,
  empty,
  maxHeight = 150,
}: {
  items: { id: string; label: string; hint?: string }[];
  selected: string[];
  onToggle: (id: string) => void;
  empty: string;
  maxHeight?: number;
}) {
  if (items.length === 0) {
    return <div style={emptyListStyle}>{empty}</div>;
  }
  return (
    <div style={{ ...listStyle, maxHeight }}>
      {items.map((it) => (
        <label key={it.id} style={{ display: 'flex', alignItems: 'center', gap: 8, padding: '4px 0', cursor: 'pointer' }}>
          <input type="checkbox" checked={selected.includes(it.id)} onChange={() => onToggle(it.id)} />
          <span style={{ fontSize: 12, color: 'var(--text-body)' }}>
            {it.label}
            {it.hint && <span style={{ color: 'var(--text-faded)', marginLeft: 8, fontSize: 11 }}>{it.hint}</span>}
          </span>
        </label>
      ))}
    </div>
  );
}

export function ErrorBanner({ message }: { message: string | null }) {
  if (!message) return null;
  return (
    <div className="tone-panel danger" style={{ marginTop: 10, padding: '8px 12px', borderRadius: 4, fontSize: 12 }}>
      {message}
    </div>
  );
}

const inputStyle: CSSProperties = {
  width: '100%',
  height: 34,
  padding: '0 12px',
  background: 'var(--bg-input)',
  border: '1px solid var(--border)',
  borderRadius: 4,
  color: 'var(--text-body)',
  fontSize: 12,
  fontFamily: 'inherit',
  outline: 'none',
};
const labelStyle: CSSProperties = {
  display: 'block',
  fontSize: 11,
  color: 'var(--text-muted)',
  textTransform: 'uppercase',
  letterSpacing: '0.08em',
  marginBottom: 6,
};
const listStyle: CSSProperties = {
  overflowY: 'auto',
  border: '1px solid var(--border)',
  borderRadius: 4,
  padding: '8px 12px',
  background: 'var(--bg-input)',
};
const emptyListStyle: CSSProperties = {
  padding: '10px 12px',
  background: 'var(--bg-input)',
  border: '1px solid var(--border)',
  borderRadius: 4,
  fontSize: 11,
  color: 'var(--text-faded)',
};
