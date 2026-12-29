import { Children, cloneElement, isValidElement, useId, useState } from 'react';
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

/**
 * A whole number. What is typed stays as it is while the field is in use, so
 * that it can be emptied; an empty field counts as the smallest value.
 */
export function NumberInput({ value, onValue, ...props }: Omit<InputHTMLAttributes<HTMLInputElement>, 'value' | 'onChange' | 'onBlur'> & { value: number; onValue: (n: number) => void }) {
  const [text, setText] = useState<string | null>(null);
  return (
    <TextInput {...props} type="number" value={text ?? value}
      onChange={(e) => { setText(e.target.value); onValue(parseInt(e.target.value) || Number(props.min ?? 0)); }}
      onBlur={() => setText(null)} />
  );
}

/** The digits of a one-time code; apps and mails show it as "123 456". */
export const sixDigits = (typed: string) => typed.replace(/\D/g, '').slice(0, 6);

export const TextArea = (props: TextareaHTMLAttributes<HTMLTextAreaElement>) => (
  <textarea {...props} style={{ ...inputStyle, height: 'auto', minHeight: 80, padding: '8px 12px', ...(props.style ?? {}) }} />
);

export const Select = (props: SelectHTMLAttributes<HTMLSelectElement>) => (
  <select {...props} style={{ ...inputStyle, ...(props.style ?? {}) }} />
);

const CONTROLS: unknown[] = ['input', 'select', 'textarea', TextInput, NumberInput, TextArea, Select];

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
