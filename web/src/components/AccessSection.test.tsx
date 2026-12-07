import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { ME, makeTarget, renderWithMe } from '../test/helpers';
import { AccessSection } from './AccessSection';

const prod = makeTarget({
  id: 'app-prod',
  role: 'deploy:app-prod',
  permissions: { deploy: false, override: false, maintenance: false },
  autoDeploy: { from: ['branch', 'release'], branches: ['main'] },
  access: {
    deploy: [['platform-admin'], ['project:org/app:developer', 'deploy:app-prod'], ['project:org/app:maintainer', 'deploy:app-prod']],
    override: [['platform-admin'], ['project:org/app:maintainer', 'deploy:app-prod']],
    maintenance: [['platform-admin'], ['project:org/app:maintainer']],
  },
});

describe('AccessSection', () => {
  it('lists the role groups, marks own roles and names what is missing', () => {
    renderWithMe(<AccessSection target={prod} />);
    expect(screen.getAllByText('deploy:app-prod').length).toBeGreaterThan(1);
    expect(screen.getAllByText('(yours)').length).toBe(1); // project:org/app:developer
    expect(screen.getByText('From branch main, releases, when the build\'s deploy.json asks for it')).toBeTruthy();
    expect(screen.getByText('Role changes in Keycloak apply here within 5 min.')).toBeTruthy();
  });

  it('says how roles change when refresh is off and shows no lock row without a lock', () => {
    renderWithMe(<AccessSection target={{ ...prod, lockable: false, autoDeploy: undefined }} />, { ...ME, roleRefreshSeconds: 0 });
    expect(screen.queryByText('Take over the lock')).toBeNull();
    expect(screen.getByText('Off')).toBeTruthy();
    expect(screen.getByText('Roles are read at login: log out and in again after a role change.')).toBeTruthy();
  });

  it('hides the role change hint when the user may do everything', () => {
    const all = { deploy: true, override: true, maintenance: true };
    renderWithMe(<AccessSection target={{ ...prod, permissions: all }} />);
    expect(screen.queryByText(/Role changes/)).toBeNull();
  });
});
