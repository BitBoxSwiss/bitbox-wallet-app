// SPDX-License-Identifier: Apache-2.0

import '../../../__mocks__/i18n';
import { render, screen } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import type { TTransaction } from '@/api/account';
import { Transaction } from './transaction';

const amount = { amount: '1', unit: 'BTC', estimated: false } as const;
const tx: TTransaction = {
  addresses: [], amount, amountAtTime: amount, deductedAmountAtTime: amount, fee: amount,
  feeRateInfo: '', gas: 0, nonce: null, internalID: 'id', note: 'payment', txID: 'id',
  numConfirmations: 0, numConfirmationsComplete: 6, status: 'pending', type: 'receive',
  time: null, size: 0, vsize: 0, weight: 0,
};

// Pending and legacy payments keep their usual status. Only a rejected proof replaces the date with a badge.
it('shows the verification badge only for an invalid proof', () => {
  const row = (spvStatus?: TTransaction['spvStatus']) => (
    <Transaction {...tx} spvStatus={spvStatus} onShowDetail={vi.fn()} />
  );
  const { rerender } = render(row());
  for (const status of [undefined, 'unconfirmed', 'awaitingProof', 'verified'] as const) {
    rerender(row(status));
    expect(screen.queryByText('transaction.notVerified')).toBeNull();
  }
  rerender(row('failed'));
  expect(screen.getByText('transaction.notVerified')).toBeInTheDocument();
  rerender(row('verified'));
  expect(screen.queryByText('transaction.notVerified')).toBeNull();
});
