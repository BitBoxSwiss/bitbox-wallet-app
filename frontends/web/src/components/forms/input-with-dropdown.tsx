// SPDX-License-Identifier: Apache-2.0

import { forwardRef, useState } from 'react';
import type { TBaseInputProps } from './types';
import { useMediaQuery } from '@/hooks/mediaquery';
import { Dropdown, TGroupedOption, TOption } from '@/components/dropdown/dropdown';
import { ChevronDownDark } from '@/components/icon';
import styles from './input-with-dropdown.module.css';

export type TInputWithDropdownProps<T, TExtra = object> = Omit<TBaseInputProps, 'transparent'> & {
  dropdownOptions?: TOption<T>[] | TGroupedOption<T, TExtra>[];
  dropdownValue?: TOption<T> | null;
  onDropdownChange?: (selected: TOption<T>) => void;
  dropdownPlaceholder?: string;
  dropdownTitle?: string;
  inputContent?: React.ReactNode;
  isOptionDisabled?: (option: TOption<T>) => boolean;
  renderGroupHeader?: (group: TGroupedOption<T, TExtra>) => React.ReactNode;
  renderOptions?: (option: TOption<T>, isSelectedValue: boolean) => React.ReactNode;
};

export const InputWithDropdown = forwardRef<HTMLInputElement, TInputWithDropdownProps<any, any>>(({
  id,
  label = '',
  error,
  align = 'left',
  className = '',
  classNameInputField = '',
  type = 'text',
  labelSection,
  dropdownOptions = [],
  dropdownValue,
  onDropdownChange,
  dropdownPlaceholder = 'Select...',
  dropdownTitle = '',
  inputContent,
  isOptionDisabled,
  children,
  renderGroupHeader,
  renderOptions,
  onFocus,
  onBlur,
  ...props
}: TInputWithDropdownProps<any, any>, ref) => {
  const isMobile = useMediaQuery('(max-width: 768px)');
  const [focused, setFocused] = useState(false);
  const hasContent = Boolean(inputContent);
  const showContent = hasContent && !focused;
  const inputFieldClasses = `${styles.inputField || ''} ${children ? '' : styles.inputFieldWithoutIcon || ''} ${classNameInputField}`;
  const wrapperClasses = `${styles.inputDropdownWrapper || ''} ${hasContent ? styles.withContent || '' : ''} ${showContent ? styles.showContent || '' : ''}`;

  return (
    <div className={`
      ${styles.input || ''}
      ${styles[`align-${align}`] || ''}
      ${className}
      `}>
      {label || labelSection ? (
        <div className={styles.labelContainer}>
          {label ? (
            <label htmlFor={id} className={error ? styles.errorText : ''}>
              {label}
              {error ? (
                <span>
                  :{' '}
                  <span>{error.toString()}</span>
                </span>
              ) : null}
            </label>
          ) : null}
          {labelSection ? <div className={styles.labelSection}>{labelSection}</div> : null}
        </div>
      ) : null}
      <div className={wrapperClasses}>
        <div className={styles.inputFieldWrapper}>
          <input
            autoComplete="off"
            autoCorrect="off"
            spellCheck={false}
            type={type}
            className={inputFieldClasses}
            id={id}
            ref={ref}
            {...props}
            onFocus={event => {
              setFocused(true);
              onFocus?.(event);
            }}
            onBlur={event => {
              setFocused(false);
              onBlur?.(event);
            }}
          />
          {hasContent && (
            <div
              aria-hidden="true"
              className={`${inputFieldClasses} ${styles.inputContent || ''}`}>
              {inputContent}
            </div>
          )}
          {children && <div className={styles.inputActions}>{children}</div>}
        </div>
        {dropdownOptions.length > 0 && (
          <div className={styles.dropdownWrapper}>
            <Dropdown
              options={dropdownOptions}
              onChange={(selected) => {
                if (selected && selected.value !== null && onDropdownChange) {
                  onDropdownChange(selected as TOption<any>);
                }
              }}
              value={dropdownValue || { label: dropdownPlaceholder, value: null }}
              className={styles.dropdown}
              classNamePrefix="react-select"
              isClearable={false}
              isOptionDisabled={isOptionDisabled}
              renderTrigger={isMobile ? ({ onClick }) => (
                <button type="button" className={styles.dropdownTrigger} onClick={onClick}>
                  <ChevronDownDark />
                </button>
              ) : undefined}
              isSearchable={false}
              title={dropdownTitle}
              mobileFullScreen
              renderGroupHeader={renderGroupHeader}
              renderOptions={renderOptions}
            />
          </div>
        )}
      </div>
    </div>
  );
});
