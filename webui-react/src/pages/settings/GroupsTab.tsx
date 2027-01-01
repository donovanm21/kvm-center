import { useState } from 'react';

import { Modal } from '@/components/Modal';
import { CheckList, emptyChoices, ErrorBanner, Field, TextArea, TextInput } from '@/components/FormBits';
import { useConfirm } from '@/hooks/useConfirm';
import {
  useCreateGroup,
  useDeleteGroup,
  useGroups,
  useRoles,
  useSetGroupMembers,
  useUpdateGroup,
  useUsers,
  type AdminGroup,
} from '@/hooks/useAdminResources';

type FormMode = { mode: 'new' } | { mode: 'edit'; group: AdminGroup };

export function GroupsTab() {
  const groups = useGroups();
  const confirmFn = useConfirm();
  const roles = useRoles();
  const del = useDeleteGroup();
  const [form, setForm] = useState<FormMode | null>(null);
  const roleName = (id: string) => roles.data?.roles.find((r) => r.id === id)?.name ?? id;

  return (
    <>
      <div style={{ display: 'flex', justifyContent: 'flex-end', marginBottom: 12 }}>
        <button className="btn-primary-sm" onClick={() => setForm({ mode: 'new' })}>+ Add Group</button>
      </div>
      <div className="panel" style={{ padding: 0, overflow: 'hidden' }}>
        {groups.isLoading && <Empty>Loading…</Empty>}
        {groups.error && <Empty danger>Failed: {(groups.error as Error).message}</Empty>}
        {groups.data && groups.data.length === 0 && !groups.isLoading && <Empty>No groups yet.</Empty>}
        {groups.data && groups.data.length > 0 && (
          <table className="data-table">
            <thead>
              <tr>
                <th>Name</th>
                <th>Description</th>
                <th>Roles</th>
                <th style={{ width: 90 }}>Members</th>
                <th style={{ width: 160 }} />
              </tr>
            </thead>
            <tbody>
              {groups.data.map((g) => (
                <tr key={g.id}>
                  <td style={{ fontWeight: 500, color: 'var(--text-strong)' }}>{g.name}</td>
                  <td style={{ color: 'var(--text-muted)' }}>{g.description || '—'}</td>
                  <td>
                    {(g.role_ids ?? []).length === 0 ? (
                      <span style={{ color: 'var(--text-faded)', fontSize: 11 }}>none</span>
                    ) : (
                      [...new Set(g.role_ids)].map((rid) => (
                        <span key={rid} style={pillStyle}>{roleName(rid)}</span>
                      ))
                    )}
                  </td>
                  <td style={{ color: g.member_count ? 'var(--text-body)' : 'var(--text-faded)', fontVariantNumeric: 'tabular-nums' }}>
                    {g.member_count ?? 0}
                  </td>
                  <td style={{ display: 'flex', gap: 6 }}>
                    <button className="btn-secondary-sm" onClick={() => setForm({ mode: 'edit', group: g })}>Edit</button>
                    <button
                      className="btn-danger-sm"
                      onClick={async () => {
                        if (await confirmFn({ title: 'Delete group?', body: <>Delete <code>{g.name}</code>? Members will lose their membership.</>, confirmLabel: 'Delete' })) del.mutate(g.id);
                      }}
                    >
                      Delete
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
      {form && <GroupFormModal form={form} onClose={() => setForm(null)} />}
    </>
  );
}

function GroupFormModal({ form, onClose }: { form: FormMode; onClose: () => void }) {
  const isNew = form.mode === 'new';
  const existing = isNew ? undefined : form.group;
  const [name, setName] = useState(existing?.name ?? '');
  const [desc, setDesc] = useState(existing?.description ?? '');
  const [roleIDs, setRoleIDs] = useState<string[]>(existing?.role_ids ?? []);
  const [err, setErr] = useState<string | null>(null);
  // Set once the server has the group, so a retry after a failed member save
  // updates it instead of creating it a second time.
  const [groupID, setGroupID] = useState(existing?.id);

  const roles = useRoles();
  const users = useUsers();
  const create = useCreateGroup();
  const update = useUpdateGroup();
  const setMembers = useSetGroupMembers();

  // The live user list says who is a member; edits holds only the boxes the
  // admin changed, so a list that arrives late or is refreshed does not undo
  // them. Without edits the save skips the SetGroupMembers PUT.
  const [edits, setEdits] = useState<Record<string, boolean>>({});
  const isMember = (u: { id: string; group_ids?: string[] }) => !!existing && (u.group_ids ?? []).includes(existing.id);
  const memberIDs = (users.data ?? []).filter((u) => edits[u.id] ?? isMember(u)).map((u) => u.id);
  const membersChanged = (users.data ?? []).some((u) => (edits[u.id] ?? isMember(u)) !== isMember(u));

  const busy = create.isPending || update.isPending || setMembers.isPending;

  const toggleRole = (id: string) =>
    setRoleIDs((cur) => (cur.includes(id) ? cur.filter((x) => x !== id) : [...cur, id]));
  const toggleMember = (id: string) =>
    setEdits((cur) => ({ ...cur, [id]: !memberIDs.includes(id) }));

  const submit = async () => {
    setErr(null);
    if (!name.trim()) {
      setErr('Name is required.');
      return;
    }
    try {
      const payload = { name: name.trim(), description: desc.trim(), role_ids: roleIDs };
      let id = groupID;
      if (id) {
        await update.mutateAsync({ id, payload });
      } else {
        id = (await create.mutateAsync(payload)).id;
        setGroupID(id);
      }
      // Skip the membership PUT when nothing changed on edit (avoids the
      // "Members updated (0/0)" no-op toast).
      if (id && membersChanged) {
        await setMembers.mutateAsync({ id, userIDs: memberIDs });
      }
      onClose();
    } catch {
      /* toast from hook */
    }
  };

  return (
    <Modal
      open
      onClose={onClose}
      title={isNew ? 'New Group' : `Edit Group — ${existing?.name}`}
      width={520}
      footer={
        <>
          <button className="btn-secondary-sm" onClick={onClose} disabled={busy}>Cancel</button>
          <button className="btn-primary-sm" onClick={submit} disabled={busy}>
            {busy ? 'Saving…' : isNew ? 'Create Group' : 'Save'}
          </button>
        </>
      }
    >
      <Field label="Name">
        <TextInput autoFocus value={name} onChange={(e) => setName(e.target.value)} />
      </Field>
      <Field label="Description (optional)">
        <TextArea value={desc} onChange={(e) => setDesc(e.target.value)} rows={2} />
      </Field>
      <Field label="Roles granted to members">
        <CheckList
          items={(roles.data?.roles ?? []).map((r) => ({ id: r.id, label: r.name, hint: r.description }))}
          selected={roleIDs}
          onToggle={toggleRole}
          empty={emptyChoices(roles, 'roles', 'No roles defined yet.')}
        />
      </Field>
      <Field label={users.data ? `Members (${memberIDs.length})` : 'Members'}>
        <CheckList
          items={(users.data ?? []).map((u) => ({
            id: u.id,
            label: u.username,
            hint: u.email || (u.enabled ? undefined : 'disabled'),
          }))}
          selected={memberIDs}
          onToggle={toggleMember}
          empty={emptyChoices(users, 'users', 'No users yet.')}
        />
      </Field>
      <ErrorBanner message={err} />
    </Modal>
  );
}

function Empty({ children, danger = false }: { children: React.ReactNode; danger?: boolean }) {
  return (
    <div style={{ padding: 20, textAlign: 'center', fontSize: 12, color: danger ? '#F85149' : 'var(--text-muted)' }}>
      {children}
    </div>
  );
}

const pillStyle: React.CSSProperties = {
  display: 'inline-block',
  padding: '2px 8px',
  background: 'var(--surface-3)',
  borderRadius: 10,
  fontSize: 10,
  marginRight: 4,
  color: 'var(--text-body)',
};
