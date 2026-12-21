// SPDX-License-Identifier: Apache-2.0

import '../../../__mocks__/i18n';
import { act, render, screen } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import { apiSubscribe } from '@/utils/event';
import { apiGet } from '@/utils/request';
import { SPVWarning } from './spv-warning';

vi.mock('@/utils/event', () => ({ apiSubscribe: vi.fn(() => () => {}) }));
vi.mock('@/utils/request', () => ({ apiGet: vi.fn() }));

const status = (hasVerificationFailures: boolean) => ({ success: true, hasVerificationFailures });

const expectWarning = (visible: boolean) => {
  if (visible) {
    expect(screen.getByRole('alert')).toHaveTextContent('warning.spvFailed');
  } else {
    expect(screen.queryByRole('alert')).toBeNull();
  }
};

// Start with the persisted status. An older reload arriving last must neither hide a
// new warning nor bring it back after the final verification failure has cleared.
it.each([true, false])('keeps the latest verification status when failures change to %s', async hasFailures => {
  const older = Promise.withResolvers<ReturnType<typeof status>>();
  vi.mocked(apiGet)
    .mockResolvedValueOnce(status(!hasFailures))
    .mockReturnValueOnce(older.promise)
    .mockResolvedValueOnce(status(hasFailures));

  await act(async () => {
    render(<SPVWarning />);
  });
  expectWarning(!hasFailures);

  const notify = vi.mocked(apiSubscribe).mock.lastCall![1];
  const reload = { subject: 'spv/status', action: 'reload', object: null } as const;
  await act(async () => {
    notify(reload);
    notify(reload);
  });
  expectWarning(hasFailures);

  await act(async () => {
    older.resolve(status(!hasFailures));
  });
  expectWarning(hasFailures);
});
