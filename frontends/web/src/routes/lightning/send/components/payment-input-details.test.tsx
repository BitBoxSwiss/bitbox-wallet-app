// SPDX-License-Identifier: Apache-2.0

import '../../../../../__mocks__/i18n';
import { act, render, screen } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import * as lightningApi from '@/api/lightning';
import { LNURLPayRecipientDetails } from './payment-input-details';

vi.mock('@/i18n/i18n');

// Resolving a contact name must leave the reviewed account and its provider visible.
it('keeps the address visible while contacts load and when the lookup fails', async () => {
  let rejectLookup: (reason: Error) => void = () => {};
  vi.spyOn(lightningApi, 'getLightningContacts').mockReturnValue(new Promise((_resolve, reject) => {
    rejectLookup = reject;
  }));
  const address = 'tomas@bitbox.cash';
  render(<LNURLPayRecipientDetails lnurlPay={{
    reviewID: 'review',
    address,
    domain: 'bitbox.cash',
    minAmountSat: 1,
    maxAmountSat: 1000,
  }} />);

  expect(screen.getByText(address)).toBeInTheDocument();
  expect(screen.getByText('bitbox.cash')).toBeInTheDocument();

  await act(async () => rejectLookup(new Error('Contacts unavailable')));

  expect(screen.getByText(address)).toBeInTheDocument();
});
