import { Suspense, type ComponentType } from 'react';
import { useParams } from 'react-router-dom';

/**
 * The page of one VM or host, started anew for the next one. The router keeps
 * the page when only the address changes, for example with the Back button, and
 * then what was entered for one VM would be saved to the other.
 */
export function PerItem({ param, page: Page }: { param: 'uuid' | 'id'; page: ComponentType }) {
  // A new boundary lets the router commit the destination and focus main
  // while its code loads, instead of retaining the previous page.
  const item = useParams()[param];
  const kind = param === 'uuid' ? 'virtual machine' : 'host';
  return (
    <Suspense key={param + ':' + item} fallback={<p role="status">Loading {kind}…</p>}>
      <Page />
    </Suspense>
  );
}
