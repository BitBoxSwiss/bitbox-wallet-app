// SPDX-License-Identifier: Apache-2.0

import i18n from '../../../__mocks__/i18n';
import en from '@/locales/en/app.json';
import { render, screen } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import type { TTransaction } from '@/api/account';
import { Transaction } from './transaction';
import { TxDetailHeader } from './components/tx-detail-dialog/tx-detail-header';

i18n.addResourceBundle('en', 'translation', en);

const amount = { amount: '1', unit: 'BTC', estimated: false } as const;
const tx: TTransaction = {
  addresses: [], amount, amountAtTime: amount, deductedAmountAtTime: amount, fee: amount,
  feeRateInfo: '', gas: 0, nonce: null, internalID: 'id', note: 'payment', txID: 'id',
  numConfirmations: 0, numConfirmationsComplete: 6, status: 'pending', type: 'receive',
  time: null, size: 0, vsize: 0, weight: 0,
};

// Only a rejected proof shows the badge. The backend omits the flag after recovery.
it('shows the verification badge only for an invalid proof', () => {
  const row = (verificationFailed?: boolean) => (
    <Transaction {...tx} verificationFailed={verificationFailed} onShowDetail={vi.fn()} />
  );
  const { rerender } = render(row());
  expect(screen.queryByText(en.transaction.notVerified)).toBeNull();
  rerender(row(true));
  expect(screen.getByText(en.transaction.notVerified)).toBeInTheDocument();
  rerender(row());
  expect(screen.queryByText(en.transaction.notVerified)).toBeNull();
});

// Live proof updates replace the confirmation indicator in the open dialog and clear on recovery.
it('shows rejected proofs in transaction details', () => {
  const header = (verificationFailed?: boolean) => (
    <TxDetailHeader {...tx} verificationFailed={verificationFailed} transactionInfo={tx} amountSign="+" amountAtTimeSign="+" />
  );
  const { rerender } = render(header());
  expect(screen.queryByText(en.transaction.notVerified)).toBeNull();
  rerender(header(true));
  expect(screen.getByText(en.transaction.notVerified)).toBeInTheDocument();
  expect(screen.queryByText(en.transaction.status.pending, { exact: false })).toBeNull();
  rerender(header());
  expect(screen.queryByText(en.transaction.notVerified)).toBeNull();
});
