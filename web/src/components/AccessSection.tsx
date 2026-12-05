import { Fragment } from 'react';
import type { Access, Source, Target } from '../api/types';
import { missingRoles } from '../lib/access';
import { useMe } from '../lib/me';
import { formatDuration } from '../lib/time';

const PERMISSIONS: { key: keyof Access; label: string }[] = [
  { key: 'deploy', label: 'Deploy' },
  { key: 'override', label: 'Take over the lock' },
  { key: 'maintenance', label: 'Maintenance' },
];

const SOURCES: Record<Source, string> = { pr: 'pull requests', branch: 'branches', release: 'releases' };

function autoDeploy(t: Target): string {
  if (!t.autoDeploy) return 'Off';
  const branches = t.autoDeploy.branches ?? [];
  const from = t.autoDeploy.from.map((s) => (s === 'branch' && branches.length > 0 ? `branch ${branches.join(', ')}` : SOURCES[s]));
  return `From ${from.join(', ')}, when the build's deploy.json asks for it`;
}

// AccessSection shows which Keycloak client roles grant what on a target, and
// what the current user lacks. Who holds a role is a question for Keycloak.
export function AccessSection({ target }: { target: Target }) {
  const me = useMe();
  const roles = me.user.roles;
  const shown = PERMISSIONS.filter(({ key }) => key !== 'override' || target.lockable);
  const lacking = shown.some(({ key }) => !target.permissions[key]);

  return (
    <section className="section" aria-labelledby="access-h">
      <h2 id="access-h">Access</h2>
      <dl className="kv">
        {shown.map(({ key, label }) => {
          const missing = target.permissions[key] ? [] : missingRoles(target.access[key], roles);
          return (
            <Fragment key={key}>
              <dt>{label}</dt>
              <dd>
                <ul className="plain-list">
                  {target.access[key].map((g) => (
                    <li key={g.join('+')}>
                      {g.map((r, i) => (
                        <Fragment key={r}>
                          {i > 0 && ' + '}
                          <code>{r}</code>
                          {roles.includes(r) && <span className="muted"> (yours)</span>}
                        </Fragment>
                      ))}
                    </li>
                  ))}
                </ul>
                {missing.length > 0 && (
                  <span className="muted">
                    You need <code>{missing.join(' + ')}</code>.
                  </span>
                )}
              </dd>
            </Fragment>
          );
        })}
        <dt>Auto-deploy</dt>
        <dd>{autoDeploy(target)}</dd>
      </dl>
      <p className="muted">
        Nobody deploys during maintenance, auto-deploys included.
        {target.lockable && ' While someone else holds the lock, deploying needs Take over the lock, and auto-deploys wait.'}
      </p>
      {lacking && (
        <p className="muted">
          {me.roleRefreshSeconds > 0
            ? `Role changes in Keycloak apply here within ${formatDuration(me.roleRefreshSeconds * 1000)}.`
            : 'Roles are read at login: log out and in again after a role change.'}
        </p>
      )}
    </section>
  );
}
