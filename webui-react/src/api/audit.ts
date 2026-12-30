export interface AuditEvent {
  id: string;
  at: string;
  actor_id?: string;
  actor_name?: string;
  actor_ip?: string;
  action: string;
  resource?: string;
  detail?: Record<string, string>;
  success: boolean;
  error?: string;
}

export interface AuditListReply {
  events: AuditEvent[] | null;
  request_id?: string;
  total: number;
  offset: number;
  limit: number;
}
