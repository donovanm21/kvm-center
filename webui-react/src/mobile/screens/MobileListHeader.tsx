interface Props {
  title: string;
  query: {
    isFetching: boolean;
    isError: boolean;
    refetch: () => Promise<unknown>;
  };
  summary: string | undefined;
}

export function MobileListHeader({ title, query, summary }: Props) {
  const { isFetching, isError } = query;
  return (
    <div className="m-card-row">
      <div className="m-screen-h">
        <h1 className="m-h1">{title}</h1>
        <p className="m-sub" role="status">
          {isFetching ? (summary ? 'Refreshing…' : 'Loading…')
            : summary ?? (isError ? 'Unavailable' : 'Waiting for connection…')}
        </p>
      </div>
      <button
        type="button"
        className="m-list-refresh"
        aria-disabled={isFetching}
        onClick={() => { if (!isFetching) void query.refetch(); }}
      >
        {isError ? 'Retry' : 'Refresh'}
      </button>
    </div>
  );
}
