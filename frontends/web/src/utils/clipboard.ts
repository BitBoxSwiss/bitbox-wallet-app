// SPDX-License-Identifier: Apache-2.0

import type { ClipboardEvent } from 'react';
import { runningInQtWebEngine } from './env';

export const canReadClipboard = () => (
  !runningInQtWebEngine() && typeof navigator.clipboard?.readText === 'function'
);

// Single-line inputs strip pasted line breaks before onInput. Preserve them in
// the submitted value so validation can reject an ambiguous recipient.
export const preservePastedLineBreaks = (event: ClipboardEvent, onInput: (value: string) => void) => {
  const input = event.target;
  const text = event.clipboardData.getData('text/plain');
  if (input instanceof HTMLInputElement && !input.readOnly && !input.disabled && /[\r\n]/.test(text)) {
    event.preventDefault();
    const { value, selectionStart, selectionEnd } = input;
    onInput(value.slice(0, selectionStart ?? 0) + text + value.slice(selectionEnd ?? value.length));
  }
};
