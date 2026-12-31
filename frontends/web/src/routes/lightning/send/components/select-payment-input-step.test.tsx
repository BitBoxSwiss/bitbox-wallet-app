// SPDX-License-Identifier: Apache-2.0

import '../../../../../__mocks__/i18n';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import { SelectPaymentInputStep } from './select-payment-input-step';

vi.mock('@/i18n/i18n');
vi.mock('../../contacts/use-contacts');

// A native paste must not silently join multiple lines into a different valid address.
it('preserves pasted line breaks in the submitted address', async () => {
  const onSubmit = vi.fn().mockResolvedValue(false);
  render(
    <SelectPaymentInputStep
      activeAccounts={[]}
      initialRecipientAddress="alice@"
      onCancel={vi.fn()}
      onClearError={vi.fn()}
      onSubmit={onSubmit}
    />
  );
  fireEvent.paste(screen.getByRole('textbox'), { clipboardData: { getData: () => 'exam\nple.com' } });
  fireEvent.click(screen.getByText('button.continue'));
  await waitFor(() => expect(onSubmit).toHaveBeenCalledWith('alice@exam\nple.com'));
});
