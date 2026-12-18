// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// aiJob - English part. Local model notice and job state.

const aiJob = {
  aiJob: {
    notice: 'The local model is working. It can be slow on the CPU; you can close this window and the result will appear here when it is ready.',
    hint: 'The local model runs on your server\'s CPU, so an answer can take a few minutes. The work continues on the server: you can close the window and come back. No limit is set by default (an admin can set one in Settings → Assistant). With a large external model, answers take seconds.',
    queued: 'Queued: position {pos}',
    waking: 'Waking the model (it was idle)',
    warming: 'The model is warming up (it can take a couple of minutes after a switch or restart) · {time}',
    ruleBased: 'Preparing the rule-based result · {time}',
    running: 'Running · {time}',
    cancel: 'Cancel',
    ruleNow: 'Show the rule-based result now',
    cancelling: 'cancelling… (the model is freeing up)',
    cancelled: 'Cancelled.',
    resumed: 'Your earlier request is still running; the result will appear here when it is ready.',
    settings: {
      title: 'Local model wait limit',
      hint: 'How long to wait for one local-model answer at most. The default is unlimited: the system waits as long as the model is running. When the limit is reached the flow uses its rule-based result.',
      unlimited: 'Unlimited',
      minutes: '{n} min',
      saved: 'Saved.',
    },
  },
};

export default aiJob;
