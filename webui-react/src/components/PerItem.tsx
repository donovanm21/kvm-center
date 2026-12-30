import type { ComponentType } from 'react';
import { useParams } from 'react-router-dom';

/**
 * The page of one VM or host, started anew for the next one. The router keeps
 * the page when only the address changes, for example with the Back button, and
 * then what was entered for one VM would be saved to the other.
 */
export function PerItem({ param, page: Page }: { param: string; page: ComponentType }) {
  return <Page key={useParams()[param]} />;
}
