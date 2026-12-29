import { useCallback, useEffect, useState } from 'react';

/**
 * A form filled from loaded settings. Later answers fill it again only while
 * it holds no unsaved edits. Call saved(form) when the server has accepted it.
 */
export function useSettingsForm<T extends object>(loaded: T | undefined) {
  const [state, setState] = useState<{ form: T | null; unedited: T | null }>({ form: null, unedited: null });

  useEffect(() => {
    if (loaded) setState((s) => (s.form === s.unedited ? { form: loaded, unedited: loaded } : s));
  }, [loaded]);

  const setForm = useCallback((form: T) => setState((s) => ({ ...s, form })), []);
  const saved = useCallback((accepted: T) => setState((s) => ({ ...s, unedited: accepted })), []);
  return { form: state.form, edited: state.form !== state.unedited, setForm, saved };
}
