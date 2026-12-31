interface Props {
  title: string;
  query: {
    data: readonly unknown[] | undefined;
    isFetching: boolean;
    isError: boolean;
    refetch: () => Promise<unknown>;
  };
  countLabel: string;
}

export function MobileListHeader({ title, query, countLabel }: Props) {
  const { data, isFetching, isError } = query;
  return (
    <div className="m-card-row">
      <div className="m-screen-h">
        <h1 className="m-h1">{title}</h1>
        <p className="m-sub" role="status">
          {isFetching ? (data ? 'Refreshing…' : 'Loading…')
            : data ? `${data.length} ${countLabel}` : isError ? 'Unavailable' : 'Waiting for connection…'}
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
