import React from 'react';
import { ToastProvider } from '../components/ui/ToastProvider';
import { DraftsProvider } from '../runtime/DraftsContext';
import { LowPowerProvider } from '../runtime/LowPowerContext';
import { RuntimeProvider } from '../runtime/RuntimeContext';

export function AppProviders({ children }: { children: React.ReactNode }) {
  return (
    <LowPowerProvider>
      <RuntimeProvider>
        <DraftsProvider>
          <ToastProvider>{children}</ToastProvider>
        </DraftsProvider>
      </RuntimeProvider>
    </LowPowerProvider>
  );
}
