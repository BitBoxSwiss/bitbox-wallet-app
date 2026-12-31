// SPDX-License-Identifier: Apache-2.0

import '../../../../__mocks__/i18n';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import * as lightningApi from '@/api/lightning';
import { ContactForm } from './contact-form';

vi.mock('@/i18n/i18n');

// Replacing part of a contact address must preserve pasted line breaks for validation.
it('submits the multiline replacement without joining the domain', async () => {
  const save = vi.spyOn(lightningApi, 'postLightningContact').mockResolvedValue({ success: false });
  const contact = { id: '1', name: 'Alice', address: 'alice@old.com' };
  render(<ContactForm contact={contact} onCancel={vi.fn()} onDone={vi.fn()} />);
  const input = screen.getByLabelText<HTMLInputElement>('lightning.settings.setLightningAddress');
  input.setSelectionRange(6, 9);
  fireEvent.paste(input, { clipboardData: { getData: () => 'exam\r\nple' } });
  fireEvent.click(screen.getByText('button.save'));
  await waitFor(() => expect(save).toHaveBeenCalledWith({ ...contact, address: 'alice@exam\r\nple.com' }));
});
