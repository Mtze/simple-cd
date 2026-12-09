import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import type { Permissions, Target } from '../api/types';
import { makeTarget, renderWithMe } from '../test/helpers';
import { TargetCard } from './TargetCard';

const perms = (p: Partial<Permissions> = {}): Permissions => ({ deploy: false, override: false, maintenance: false, ...p });
const lockedBy = (holder: string) => ({ holder, until: new Date(Date.now() + 42 * 60_000).toISOString() });

function renderCard(t: Partial<Target>) {
  return renderWithMe(<TargetCard target={makeTarget(t)} onChanged={() => {}} />);
}

const btn = (name: string) => screen.queryByRole('button', { name });

describe('TargetCard actions', () => {
  it('renders no actions for read-only users', () => {
    renderCard({ status: 'locked', lock: lockedBy('bob') });
    expect(btn('Release lock')).toBeNull();
    expect(btn('Start maintenance')).toBeNull();
    expect(btn('End maintenance')).toBeNull();
  });

  it('shows the lock holder with a countdown', () => {
    renderCard({ status: 'locked', lock: lockedBy('bob') });
    expect(screen.getByText(/Locked by bob/).textContent).toBe('Locked by bob, 42 min left');
  });

  it('lets the lock holder release their own lock', () => {
    renderCard({ status: 'locked', lock: lockedBy('alice'), permissions: perms({ deploy: true }) });
    expect(btn('Release lock')).not.toBeNull();
  });

  it("hides release for someone else's lock without override", () => {
    renderCard({ status: 'locked', lock: lockedBy('bob'), permissions: perms({ deploy: true }) });
    expect(btn('Release lock')).toBeNull();
  });

  it("allows release of someone else's lock with override", () => {
    renderCard({ status: 'locked', lock: lockedBy('bob'), permissions: perms({ deploy: true, override: true }) });
    expect(btn('Release lock')).not.toBeNull();
  });

  it('shows maintenance toggles only with the maintenance permission', () => {
    renderCard({ permissions: perms({ deploy: true, override: true }) });
    expect(btn('Start maintenance')).toBeNull();
  });

  it('offers to start or end maintenance', () => {
    const { unmount } = renderCard({ permissions: perms({ maintenance: true }) });
    expect(btn('Start maintenance')).not.toBeNull();
    unmount();

    renderCard({
      status: 'maintenance',
      maintenance: { reason: 'Docker upgrade', by: 'carol', since: new Date().toISOString() },
      permissions: perms({ maintenance: true }),
    });
    expect(btn('End maintenance')).not.toBeNull();
    expect(screen.getByText('Docker upgrade')).toBeTruthy();
  });
});

describe('TargetCard url', () => {
  it('offers to open the environment when the target has a url', () => {
    renderCard({ url: 'https://app-test.example.org' });
    const link = screen.getByRole('link', { name: 'Open app-test' }) as HTMLAnchorElement;
    expect(link.href).toBe('https://app-test.example.org/');
    expect(link.target).toBe('_blank');
  });

  it('shows no open link without a url', () => {
    renderCard({});
    expect(screen.queryByRole('link', { name: 'Open app-test' })).toBeNull();
  });
});

describe('TargetCard agent', () => {
  const agent = { online: true, ready: true, lastSeen: new Date().toISOString(), checks: [{ name: 'vault', ok: true }] };

  it('shows a ready agent without warnings', () => {
    renderCard({ agent });
    expect(screen.getByText('agent ready')).toBeTruthy();
    expect(screen.queryByText(/offline|failed|Drift/)).toBeNull();
  });

  it('warns about an offline agent', () => {
    renderCard({ agent: { ...agent, online: false, ready: false } });
    expect(screen.getByText('agent offline')).toBeTruthy();
    expect(screen.getByText(/The target agent is offline/)).toBeTruthy();
  });

  it('names failed checks and drift', () => {
    renderCard({
      agent: { ...agent, ready: false, checks: [{ name: 'helm', ok: false, detail: 'helm not found' }] },
      state: [{ slot: '', reportedAt: new Date().toISOString(), drift: ['Deployment app runs nginx:2, not nginx:1'] }],
    });
    expect(screen.getByText('agent not ready')).toBeTruthy();
    expect(screen.getByText(/Agent check helm failed/).textContent).toContain('helm not found');
    expect(screen.getByText(/Drift: Deployment app runs nginx:2/)).toBeTruthy();
  });
});
