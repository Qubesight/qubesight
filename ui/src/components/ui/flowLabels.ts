// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Accessible names and hints of the React Flow controls (zoom in / zoom out / fit view, minimap) in the selected language.
// The library defaults are English ("Zoom In", "Fit View"); this is passed to every ReactFlow as ariaLabelConfig.

import { useMemo } from 'react';
import { useI18n } from '@/i18n';

export function useFlowAriaLabels() {
  const { t } = useI18n();
  return useMemo(
    () => ({
      'controls.ariaLabel': t('miscUi.flow.controls'),
      'controls.zoomIn.ariaLabel': t('miscUi.flow.zoomIn'),
      'controls.zoomOut.ariaLabel': t('miscUi.flow.zoomOut'),
      'controls.fitView.ariaLabel': t('miscUi.flow.fitView'),
      'controls.interactive.ariaLabel': t('miscUi.flow.interactive'),
      'minimap.ariaLabel': t('miscUi.flow.minimap'),
    }),
    [t],
  );
}
