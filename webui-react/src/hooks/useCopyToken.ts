import { useToast } from '@/hooks/useToast';
import { copyText } from '@/utils/clipboard';

/** Copies a token that is shown only once, and never claims a copy that failed. */
export function useCopyToken() {
  const { toast } = useToast();
  return async (token: string) => {
    if (await copyText(token)) toast('success', 'Token copied');
    else toast('error', 'The browser did not allow the copy. Select the token and copy it yourself.');
  };
}
