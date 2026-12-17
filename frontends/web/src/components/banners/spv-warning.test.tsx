// SPDX-License-Identifier: Apache-2.0

import '../../../__mocks__/i18n';
import { act, render, screen } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import { getSPVStatus, subscribeSPVStatus } from '@/api/coins';
import { SPVWarning } from './spv-warning';

vi.mock('@/api/coins', () => ({ getSPVStatus: vi.fn(), subscribeSPVStatus: vi.fn() }));

// The warning reflects all loaded accounts and disappears when the final failure clears.
it('shows persisted and live global verification failures', async () => {
  vi.mocked(getSPVStatus).mockResolvedValue({ success: true, hasVerificationFailures: true });
  vi.mocked(subscribeSPVStatus).mockReturnValue(() => {});
  render(<SPVWarning />);
  expect(await screen.findByRole('alert')).toHaveTextContent('warning.spvFailed');
  const notify = vi.mocked(subscribeSPVStatus).mock.calls[0]![0];
  act(() => notify({ success: true, hasVerificationFailures: false }));
  expect(screen.queryByRole('alert')).toBeNull();
  act(() => notify({ success: true, hasVerificationFailures: true }));
  expect(screen.getAllByRole('alert')).toHaveLength(1);
});
