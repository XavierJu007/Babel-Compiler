import React from 'react';
import { MotionConfig } from 'motion/react';
import { ToastProvider } from '../components/ui/ToastProvider';
import { DraftsProvider } from '../runtime/DraftsContext';
import { LowPowerProvider, useLowPower } from '../runtime/LowPowerContext';
import { RuntimeProvider } from '../runtime/RuntimeContext';

function MotionLowPowerBridge({ children }: { children: React.ReactNode }) {
  const { lowPower } = useLowPower();
  return <MotionConfig reducedMotion={lowPower ? 'always' : 'user'}>{children}</MotionConfig>;
}

export function AppProviders({ children }: { children: React.ReactNode }) {
  return (
    <LowPowerProvider>
      <MotionLowPowerBridge>
        <RuntimeProvider>
          <DraftsProvider>
            <ToastProvider>{children}</ToastProvider>
          </DraftsProvider>
        </RuntimeProvider>
      </MotionLowPowerBridge>
    </LowPowerProvider>
  );
}
