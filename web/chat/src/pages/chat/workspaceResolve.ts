export const DEFAULT_WORKSPACE_ID = 'default'

/** Pick a usable workspace id: keep current if listed, else default, else first. */
export function resolveWorkspaceId(
  workspaces: ReadonlyArray<{ id: string }>,
  currentId: string,
): string {
  const id = currentId.trim() || DEFAULT_WORKSPACE_ID
  if (workspaces.some((w) => w.id === id)) return id
  if (workspaces.some((w) => w.id === DEFAULT_WORKSPACE_ID)) return DEFAULT_WORKSPACE_ID
  return workspaces[0]?.id || DEFAULT_WORKSPACE_ID
}
