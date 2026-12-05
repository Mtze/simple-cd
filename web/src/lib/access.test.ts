import { describe, expect, it } from 'vitest';
import { missingRoles } from './access';

const deploy = [
  ['platform-admin'],
  ['project:org/app:developer', 'deploy:app-prod'],
  ['project:org/app:maintainer', 'deploy:app-prod'],
];

describe('missingRoles', () => {
  it('is empty when a group is complete', () => {
    expect(missingRoles(deploy, ['project:org/app:developer', 'deploy:app-prod'])).toEqual([]);
  });

  it('names the target role a developer lacks', () => {
    expect(missingRoles(deploy, ['project:org/app:developer'])).toEqual(['deploy:app-prod']);
  });

  it('picks the first group on a tie and never suggests platform-admin', () => {
    expect(missingRoles(deploy, ['viewer'])).toEqual(['project:org/app:developer', 'deploy:app-prod']);
  });
});
