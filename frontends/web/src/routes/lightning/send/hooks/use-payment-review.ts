// SPDX-License-Identifier: Apache-2.0

import { type TFunction } from 'i18next';
import { useCallback, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { TLightningErrorCode, TSdkError, toLightningErrorMessage } from '@/api/lightning-errors';
import { TPaymentInputType, type TLightningBitcoinPaymentInput, type TLightningBolt11Invoice, type TLightningLNURLPay, type TPreparePaymentRequest, type TPreparePaymentResponse, type TSendPaymentRequest, postPreparePayment, postSendPayment } from '@/api/lightning';
import { useDebounce } from '@/hooks/debounce';
import { useMountedRef } from '@/hooks/mount';

type TPreparedPayment = { sendAll: boolean } & (
  | { status: 'preparing'; amountSat?: number }
  | { status: 'ready'; amountSat?: number; fees: TPreparePaymentResponse }
  | { status: 'error'; amountSat?: number; error: string; fees?: TPreparePaymentResponse }
);

const isPositiveInteger = (amount?: number): amount is number => (
  typeof amount === 'number' && Number.isFinite(amount) && Number.isInteger(amount) && amount > 0
);

export type TPaymentReviewDetails = {
  type: TPaymentInputType.BITCOIN_ADDRESS;
  details: TLightningBitcoinPaymentInput;
} | {
  type: TPaymentInputType.BOLT11;
  details: TLightningBolt11Invoice;
} | {
  type: TPaymentInputType.LNURL_PAY;
  details: TLightningLNURLPay;
};

type TUsePaymentReviewProps = {
  paymentDetails: TPaymentReviewDetails;
  backToPaymentInput: (nextInputError?: string) => void;
  onSendingChange: (isSending: boolean) => void;
  onSuccess: () => void;
};

const isValidAmount = (paymentDetails: TPaymentReviewDetails, amount?: number): amount is number => {
  if (!isPositiveInteger(amount)) {
    return false;
  }
  if (paymentDetails.type === TPaymentInputType.LNURL_PAY) {
    return amount >= paymentDetails.details.minAmountSat && amount <= paymentDetails.details.maxAmountSat;
  }
  return true;
};

const invalidAmountError = (paymentDetails: TPaymentReviewDetails, t: TFunction): string => {
  if (paymentDetails.type === TPaymentInputType.LNURL_PAY) {
    return t('lightning.send.lnurlPay.invalidAmount', {
      maxAmount: paymentDetails.details.maxAmountSat,
      minAmount: paymentDetails.details.minAmountSat,
    });
  }
  return t('send.error.invalidAmount');
};

const insufficientFundsFees = (error: unknown): TPreparePaymentResponse | undefined => {
  if (!(error instanceof TSdkError)
    || error.code !== TLightningErrorCode.INSUFFICIENT_FUNDS
    || !error.data
    || !('feeSat' in error.data)) {
    return undefined;
  }
  return error.data;
};

export const usePaymentReview = ({
  paymentDetails,
  backToPaymentInput,
  onSendingChange,
  onSuccess,
}: TUsePaymentReviewProps) => {
  const { t } = useTranslation();
  const fixedAmountSat = (
    paymentDetails.type === TPaymentInputType.BOLT11
    || paymentDetails.type === TPaymentInputType.BITCOIN_ADDRESS
      ? paymentDetails.details.amountSat
      : undefined
  );
  const needsCustomAmount = fixedAmountSat === undefined;
  const mounted = useMountedRef();
  const prepareRequestId = useRef(0);
  const [sendAll, setSendAll] = useState(false);
  const [customAmount, setCustomAmount] = useState<number>();
  const debouncedCustomAmount = useDebounce(customAmount, 300);
  const [preparedPayment, setPreparedPayment] = useState<TPreparedPayment>();
  const [isSending, setIsSending] = useState(false);
  const [sendError, setSendError] = useState<string>();
  const currentAmountSat = needsCustomAmount ? (sendAll ? undefined : customAmount) : fixedAmountSat;
  const debouncedAmountSat = sendAll ? undefined : debouncedCustomAmount;
  const amountError = (
    needsCustomAmount && !sendAll && currentAmountSat !== undefined && !isValidAmount(paymentDetails, currentAmountSat)
      ? invalidAmountError(paymentDetails, t)
      : undefined
  );

  const preparePayment = useCallback(async (amountSat?: number, existingIdempotencyKey?: string, useAll = false) => {
    let preparePaymentRequest: TPreparePaymentRequest;
    switch (paymentDetails.type) {
    case TPaymentInputType.BITCOIN_ADDRESS:
      if (!useAll && !isValidAmount(paymentDetails, amountSat)) {
        return;
      }
      preparePaymentRequest = {
        type: TPaymentInputType.BITCOIN_ADDRESS,
        paymentInput: paymentDetails.details.address,
        amountSat,
        idempotencyKey: existingIdempotencyKey,
      };
      break;
    case TPaymentInputType.BOLT11:
      if (!useAll && needsCustomAmount && !isValidAmount(paymentDetails, amountSat)) {
        return;
      }
      preparePaymentRequest = {
        type: TPaymentInputType.BOLT11,
        paymentInput: paymentDetails.details.invoice,
        amountSat,
        idempotencyKey: existingIdempotencyKey,
      };
      break;
    case TPaymentInputType.LNURL_PAY:
      if (!useAll && !isValidAmount(paymentDetails, amountSat)) {
        return;
      }
      preparePaymentRequest = {
        type: TPaymentInputType.LNURL_PAY,
        paymentInput: paymentDetails.details.reviewID,
        amountSat,
        idempotencyKey: existingIdempotencyKey,
      };
      break;
    }

    if (useAll) {
      preparePaymentRequest.sendAll = true;
    }
    const requestId = ++prepareRequestId.current;
    setPreparedPayment({
      status: 'preparing',
      sendAll: useAll,
      amountSat,
    });

    try {
      const fees = await postPreparePayment(preparePaymentRequest);

      if (!mounted.current || requestId !== prepareRequestId.current) {
        return;
      }

      setPreparedPayment({
        status: 'ready',
        sendAll: useAll,
        amountSat,
        fees,
      });
    } catch (error) {
      if (!mounted.current || requestId !== prepareRequestId.current) {
        return;
      }

      if (!needsCustomAmount) {
        setPreparedPayment(undefined);
        backToPaymentInput(toLightningErrorMessage(t, error));
        return;
      }

      setPreparedPayment({
        status: 'error',
        sendAll: useAll,
        amountSat,
        error: toLightningErrorMessage(t, error),
        fees: insufficientFundsFees(error),
      });
      setSendError(undefined);
    }
  }, [
    backToPaymentInput,
    mounted,
    needsCustomAmount,
    paymentDetails,
    t,
  ]);

  const fees = (
    preparedPayment
    && preparedPayment.status !== 'preparing'
    && preparedPayment.sendAll === sendAll
    && (sendAll || !needsCustomAmount || preparedPayment.amountSat === currentAmountSat)
      ? preparedPayment.fees
      : undefined
  );

  const sendPayment = useCallback(async () => {
    if (!sendAll && needsCustomAmount && !isValidAmount(paymentDetails, currentAmountSat)) {
      setSendError(invalidAmountError(paymentDetails, t));
      return;
    }

    if (preparedPayment?.status !== 'ready' || !fees) {
      return;
    }

    const amountSat = sendAll ? fees.totalDebitSat : currentAmountSat;
    if (amountSat === undefined) {
      return;
    }
    setIsSending(true);
    setSendError(undefined);

    try {
      const sendPaymentRequest: TSendPaymentRequest = (() => {
        switch (paymentDetails.type) {
        case TPaymentInputType.BITCOIN_ADDRESS:
          if (fees.idempotencyKey === undefined) {
            throw new TSdkError('idempotency key missing', TLightningErrorCode.INVALID_PAYMENT_INPUT);
          }
          return {
            type: TPaymentInputType.BITCOIN_ADDRESS,
            paymentInput: paymentDetails.details.address,
            amountSat,
            approvedFeeSat: fees.feeSat,
            idempotencyKey: fees.idempotencyKey,
          };
        case TPaymentInputType.BOLT11:
          if (fees.idempotencyKey === undefined) {
            throw new TSdkError('idempotency key missing', TLightningErrorCode.INVALID_PAYMENT_INPUT);
          }
          return {
            type: TPaymentInputType.BOLT11,
            paymentInput: paymentDetails.details.invoice,
            amountSat: paymentDetails.details.amountSat === undefined ? amountSat : undefined,
            approvedFeeSat: fees.feeSat,
            idempotencyKey: fees.idempotencyKey,
          };
        case TPaymentInputType.LNURL_PAY:
          if (fees.idempotencyKey === undefined) {
            throw new TSdkError('idempotency key missing', TLightningErrorCode.INVALID_PAYMENT_INPUT);
          }
          return {
            type: TPaymentInputType.LNURL_PAY,
            paymentInput: paymentDetails.details.reviewID,
            amountSat,
            approvedFeeSat: fees.feeSat,
            idempotencyKey: fees.idempotencyKey,
          };
        }
      })();
      if (sendAll) {
        sendPaymentRequest.sendAll = true;
      }
      await postSendPayment(sendPaymentRequest);
      onSuccess();
    } catch (error) {
      if (!mounted.current) {
        return;
      }

      setIsSending(false);
      const errorMessage = toLightningErrorMessage(t, error);

      if (error instanceof TSdkError && (
        error.code === TLightningErrorCode.INVOICE_ALREADY_USED
        || error.code === TLightningErrorCode.PAYMENT_FAILED
      )) {
        backToPaymentInput(errorMessage);
        return;
      }
      // It is possible that the fee retrieved during the prepare phase is no longer valid and that we need to re-prepare.
      if (error instanceof TSdkError && error.code === TLightningErrorCode.PAYMENT_APPROVAL_REQUIRED) {
        setSendError(errorMessage);
        // Fixed-amount BOLT11 invoices already encode the amount.
        const amountSat = (
          paymentDetails.type === TPaymentInputType.BOLT11 && paymentDetails.details.amountSat !== undefined
            ? undefined
            : sendAll ? fees.totalDebitSat : currentAmountSat
        );
        await preparePayment(amountSat, fees.idempotencyKey, sendAll);
        return;
      }

      setSendError(errorMessage);
    }
  }, [
    backToPaymentInput,
    fees,
    mounted,
    needsCustomAmount,
    onSuccess,
    currentAmountSat,
    paymentDetails,
    preparedPayment?.status,
    preparePayment,
    sendAll,
    t,
  ]);

  useEffect(() => {
    onSendingChange(isSending);
  }, [isSending, onSendingChange]);

  useEffect(() => {
    prepareRequestId.current += 1;
    setCustomAmount(undefined);
    setSendAll(false);
    setPreparedPayment(undefined);
    setIsSending(false);
    setSendError(undefined);

    if (!needsCustomAmount) {
      preparePayment(paymentDetails.type === TPaymentInputType.BITCOIN_ADDRESS
        ? fixedAmountSat
        : undefined);
    }
  }, [fixedAmountSat, needsCustomAmount, paymentDetails, preparePayment]);

  useEffect(() => {
    if (!needsCustomAmount) {
      return;
    }

    prepareRequestId.current += 1;
    setSendError(undefined);
    setPreparedPayment(undefined);
  }, [currentAmountSat, needsCustomAmount, paymentDetails.type, sendAll]);

  useEffect(() => {
    if (!needsCustomAmount || (!sendAll && (debouncedAmountSat !== currentAmountSat || currentAmountSat === undefined))) {
      return;
    }

    preparePayment(currentAmountSat, undefined, sendAll);
  }, [currentAmountSat, debouncedAmountSat, needsCustomAmount, preparePayment, sendAll]);

  return {
    canSend: preparedPayment?.status === 'ready' && !!fees,
    customAmount,
    amountError,
    fees,
    isSending,
    preparedPayment,
    sendError,
    sendPayment,
    sendAll,
    setSendAll,
    setCustomAmount,
  };
};
