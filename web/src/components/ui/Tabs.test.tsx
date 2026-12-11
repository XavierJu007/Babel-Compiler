import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import Tabs, { type TabItem } from './Tabs';

describe('Tabs', () => {
  const items: TabItem<'a' | 'b' | 'c'>[] = [
    { id: 'a', label: '第一项' },
    { id: 'b', label: '第二项', badge: 2 },
    { id: 'c', label: '第三项' },
  ];

  it('renders ARIA tablist semantics and supports ArrowLeft/ArrowRight/Home/End keyboard navigation', () => {
    const onChange = vi.fn();
    render(<Tabs items={items} activeId="a" onChange={onChange} ariaLabel="测试导航" />);

    const tablist = screen.getByRole('tablist', { name: '测试导航' });
    expect(tablist).toBeInTheDocument();

    const tabA = screen.getByRole('tab', { name: '第一项' });
    const tabB = screen.getByRole('tab', { name: /第二项/ });
    const tabC = screen.getByRole('tab', { name: '第三项' });

    expect(tabA).toHaveAttribute('aria-selected', 'true');
    expect(tabB).toHaveAttribute('aria-selected', 'false');

    tabA.focus();
    fireEvent.keyDown(tabA, { key: 'ArrowRight' });
    expect(onChange).toHaveBeenLastCalledWith('b');

    fireEvent.keyDown(tabB, { key: 'End' });
    expect(onChange).toHaveBeenLastCalledWith('c');

    fireEvent.keyDown(tabC, { key: 'ArrowRight' });
    expect(onChange).toHaveBeenLastCalledWith('a');

    fireEvent.keyDown(tabA, { key: 'ArrowLeft' });
    expect(onChange).toHaveBeenLastCalledWith('c');

    fireEvent.keyDown(tabC, { key: 'Home' });
    expect(onChange).toHaveBeenLastCalledWith('a');
  });
});
