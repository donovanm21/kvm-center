import React from 'react';
import ReactDOM from 'react-dom/client';
import { QueryCache, QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { BrowserRouter } from 'react-router-dom';

import { ApiError, UnauthorizedError } from './api/client';
import { qk } from './queryKeys';
import { App } from './App';
import './styles/globals.css';

// Single query client for the whole app. Stale time matches the coarse
// polling cadence of v3 — once the SSE push layer lands this drops to
// Infinity for most queries (cache stays fresh because the server
// invalidates explicitly).
const inventory = [qk.hosts(), qk.vms(), qk.migrations()];
const denied = (error: Error) =>
  error instanceof UnauthorizedError || (error instanceof ApiError && error.status === 403);

const queryClient = new QueryClient({
  queryCache: new QueryCache({
    onError(error, query) {
      // Keep transient failures recoverable, but drop a refused inventory
      // response from every observer, including subsequent offline retries.
      if (denied(error) && query.queryKey.length === 1 && inventory.some(([key]) => key === query.queryKey[0])) {
        query.setState({ data: undefined, dataUpdatedAt: 0 });
      }
    },
  }),
  defaultOptions: {
    queries: {
      staleTime: 10_000,
      refetchOnWindowFocus: false,
      retry: (failures, error) => failures < 1 && !denied(error),
    },
  },
});

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <QueryClientProvider client={queryClient}>
      <BrowserRouter>
        <App />
      </BrowserRouter>
    </QueryClientProvider>
  </React.StrictMode>,
);
