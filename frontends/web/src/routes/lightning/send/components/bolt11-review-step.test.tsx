// SPDX-License-Identifier: Apache-2.0

import '../../../../../__mocks__/i18n';
import type { ReactNode } from 'react';
import { act, render, screen } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import { postPreparePayment, type TPreparePaymentResponse } from '@/api/lightning';
import { getBtcSatAmount } from '@/api/coins';
import { BackButtonProvider } from '@/contexts/BackButtonContext';
import { Bolt11ReviewStep } from './bolt11-review-step';

vi.mock('@/i18n/i18n');
vi.mock('@/api/coins');
vi.mock('@/components/status/status', () => ({
  Status: ({ children, hidden }: { children: ReactNode; hidden?: boolean }) => hidden ? null : <>{children}</>,
}));
vi.mock('@/api/lightning', async importOriginal => ({
  ...await importOriginal<typeof import('@/api/lightning')>(),
  postPreparePayment: vi.fn(),
}));
vi.mock('./custom-payment-amount', () => ({
  PaymentBalance: () => null,
  CustomPaymentAmount: () => null,
}));

// Fixed-amount invoices keep their review details visible while fees are being prepared.
it('shows the invoice immediately and enables sending only after fees arrive', async () => {
  const preparation = Promise.withResolvers<TPreparePaymentResponse>();
  vi.mocked(postPreparePayment).mockReturnValue(preparation.promise);
  vi.mocked(getBtcSatAmount).mockImplementation(async ({ amount }) => ({
    success: true,
    amount: { amount, unit: 'sat', estimated: false },
  }));
  render(
    <BackButtonProvider>
      <Bolt11ReviewStep
        invoice={{ invoice: 'lnbc1invoice', amountSat: 100, description: 'Test purchase' }}
        backToPaymentInput={vi.fn()}
        onSendingChange={vi.fn()}
        onSuccess={vi.fn()}
      />
    </BackButtonProvider>
  );

  expect(screen.getByRole('heading', { name: 'lightning.send.confirm.title' })).toBeInTheDocument();
  expect(screen.getByText('Test purchase')).toBeInTheDocument();
  expect(screen.getByRole('heading', { name: 'send.fee.label' })).toBeInTheDocument();
  expect(screen.queryByText('loading')).not.toBeInTheDocument();
  expect(screen.getByRole('button', { name: 'generic.send' })).toBeDisabled();

  await act(async () => preparation.resolve({
    amountSat: 100, feeSat: 1, totalDebitSat: 101,
    idempotencyKey: '00000000-0000-4000-8000-000000000001',
  }));

  expect(screen.getByText('Test purchase')).toBeInTheDocument();
  expect(screen.getByRole('button', { name: 'generic.send' })).toBeEnabled();
});
