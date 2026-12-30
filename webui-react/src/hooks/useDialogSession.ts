import { useEffect, useRef } from 'react';

/**
 * A request can outlive the dialog that sent it: the dialog can be closed and
 * opened again while a VM is being created. Take `session.current` before the
 * request; if it differs afterwards, the answer is not for what is open now.
 */
export function useDialogSession(open: boolean) {
  const session = useRef(0);
  useEffect(() => { session.current++; }, [open]);
  return session;
}
