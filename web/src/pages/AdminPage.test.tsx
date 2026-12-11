import { screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { json, ME, mockFetch, renderWithMe } from '../test/helpers';
import { AdminPage, keycloakImport } from './AdminPage';

const list = {
  clientId: 'simple-cd',
  realmSettingsUrl: 'https://kc.example.org/admin/main/console/#/main/realm-settings',
  roles: [
    { name: 'platform-admin', description: 'everything' },
    { name: 'project:org/app:developer', description: 'deploy org/app' },
  ],
};

afterEach(() => {
  vi.unstubAllGlobals();
  window.history.replaceState(null, '', '/');
});

describe('AdminPage roles', () => {
  it('lists the roles and offers the Keycloak import', async () => {
    window.history.replaceState(null, '', '/admin?tab=roles');
    mockFetch({ 'GET /api/admin/roles': () => json(200, list) });
    renderWithMe(<AdminPage />, { ...ME, isAdmin: true });

    expect(await screen.findByText('project:org/app:developer')).toBeTruthy();
    const link = screen.getByRole('link', { name: 'Download Keycloak import' }) as HTMLAnchorElement;
    expect(link.getAttribute('download')).toBe('simple-cd-roles.json');
    expect(decodeURIComponent(link.href.split(',')[1])).toBe(keycloakImport(list));
    const kc = screen.getByRole('link', { name: 'Open realm settings in Keycloak' }) as HTMLAnchorElement;
    expect(kc.href).toBe(list.realmSettingsUrl);
  });

  it('hides the Keycloak link for other identity providers', async () => {
    window.history.replaceState(null, '', '/admin?tab=roles');
    mockFetch({ 'GET /api/admin/roles': () => json(200, { ...list, realmSettingsUrl: '' }) });
    renderWithMe(<AdminPage />, { ...ME, isAdmin: true });

    expect(await screen.findByText('project:org/app:developer')).toBeTruthy();
    expect(screen.queryByRole('link', { name: 'Open realm settings in Keycloak' })).toBeNull();
  });

  it('builds a partial import that skips existing roles', () => {
    expect(JSON.parse(keycloakImport(list))).toEqual({
      ifResourceExists: 'SKIP',
      roles: { client: { 'simple-cd': list.roles } },
    });
  });
});

describe('AdminPage agents', () => {
  it('lists agents with status and checks', async () => {
    window.history.replaceState(null, '', '/admin?tab=agents');
    const seen = new Date().toISOString();
    mockFetch({
      'GET /api/admin/agents': () =>
        json(200, {
          vaultError: 'connection refused',
          agents: [
            { target: 'app-test', configured: true, type: 'helm', agent: { online: true, ready: false, host: 'node-1', version: '1.2.0', lastSeen: seen, checks: [{ name: 'kubernetes', ok: false, detail: 'forbidden' }] }, runs: [] },
            { target: 'ghost', configured: false, agent: { online: false, ready: false, lastSeen: seen, checks: [] }, runs: [] },
            { target: 'new-one', configured: true, type: 'compose', agent: { online: false, ready: false, checks: [] }, runs: [] },
          ],
        }),
    });
    renderWithMe(<AdminPage />, { ...ME, isAdmin: true });

    expect(await screen.findByText('node-1')).toBeTruthy();
    expect(screen.getByText('agent not ready')).toBeTruthy();
    expect(screen.getByText(/failed kubernetes/)).toBeTruthy();
    expect(screen.getByText('not in the configuration')).toBeTruthy();
    expect(screen.getByText('never connected')).toBeTruthy();
    expect(screen.getByText(/Vault is not reachable/)).toBeTruthy();
  });
});

describe('AdminPage fragments', () => {
  it('shows active and rejected project fragments', async () => {
    window.history.replaceState(null, '', '/admin?tab=fragments');
    mockFetch({
      'GET /api/admin/fragments': () =>
        json(200, {
          fragments: [
            { name: 'app', project: 'org/app', targets: 2, accepted: 'abc' },
            { name: 'old', project: 'org/old', targets: 1, accepted: 'def', error: 'target "x": duplicate id' },
            { name: 'bad', project: '', targets: 0, accepted: '', error: 'project must be owner/repo' },
          ],
        }),
    });
    renderWithMe(<AdminPage />, { ...ME, isAdmin: true });

    expect(await screen.findByRole('link', { name: 'org/app' })).toBeTruthy();
    expect(screen.getByText('active')).toBeTruthy();
    expect(screen.getByText(/the last accepted content stays active: target "x": duplicate id/)).toBeTruthy();
    expect(screen.getByText(/rejected, not active: project must be owner\/repo/)).toBeTruthy();
  });

  it('says so when there are none', async () => {
    window.history.replaceState(null, '', '/admin?tab=fragments');
    mockFetch({ 'GET /api/admin/fragments': () => json(200, { fragments: [] }) });
    renderWithMe(<AdminPage />, { ...ME, isAdmin: true });
    expect(await screen.findByText(/No project fragments/)).toBeTruthy();
  });
});
