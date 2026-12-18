// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// login - English fragment (src/app/login/page.tsx). Key-parallel with login.tr.ts.
const login = {
  login: {
    brand: {
      tagline: 'Enterprise Database Security, Compliance and Real-Time Observability',
      stepMonitor: 'Monitor',
      stepDetect: 'Detect',
      stepRespond: 'Respond',
    },
    card: {
      title: "Sign in to QubeSight",
    },
    form: {
      username: 'Username',
      usernamePlaceholder: 'Username',
      password: 'Password',
      submit: 'Sign in',
      verifying: 'Verifying...',
    },
    divider: {
      or: 'or',
    },
    errors: {
      missingCredentials: 'Please enter your username and password.',
      authFailed: 'Authentication failed.',
      codes: {
        invalid_credentials: 'Invalid username or password.',
        too_many_attempts: 'Too many failed sign-in attempts from this address. Try again in a few minutes.',
        account_locked: 'Account temporarily locked after repeated failed attempts. Try again later or contact an access manager.',
        account_disabled: 'This account is disabled.',
        directory_unavailable: 'The directory service (LDAP) is unavailable.',
        local_login_disabled: 'While LDAP is enabled only the admin and access manager accounts can sign in with a local password. Sign in with your directory account.',
        no_role_mapped: 'Your directory account is not mapped to any QubeSight role.',
        mfa_invalid_code: 'The verification code is incorrect or already used.',
        mfa_challenge_expired: 'The verification session expired. Sign in again with your password.',
        mfa_unavailable: 'Two-step verification is temporarily unavailable. Try again shortly.',
        login_unavailable: 'Sign-in is temporarily unavailable (the account store could not be read). Try again shortly.',
      },
    },
    firstLogin: {
      awsTitle: 'First sign-in: the passwords are in AWS Secrets Manager',
      awsIntro: 'The admin and accessmgr passwords were generated when this server first started; the only copy is in your AWS account.',
      awsStep1: 'In the AWS console open CloudFormation → this stack → the Outputs tab.',
      awsStep2: 'Open the AdminSecretConsole link and choose “Retrieve secret value”.',
      awsStep3: 'Sign in as admin; you will be asked to set a new password at the first sign-in.',
      awsNote: 'Keep the backup passphrase (backup_passphrase) in your own password vault: after a total loss the backups open only with it.',
      azureTitle: 'First sign-in: the passwords are in Azure Key Vault',
      azureIntro: 'The admin and accessmgr passwords were generated when this server first started; the only copy is in the Key Vault in your Azure subscription.',
      azureStep1: "In the Azure portal open this deployment's resource group; note keyVaultName in the deployment Outputs.",
      azureStep2: 'Key Vault → Secrets → qubesight-initial-credentials → current version → “Show Secret Value”.',
      azureStep3: 'Sign in as admin; you will be asked to set a new password at the first sign-in.',
      azureNote: 'Keep the backup passphrase (backup_passphrase) in your own password vault: after a total loss the backups only open with it.',
    },
    footer: {
      securityNotice: 'End-to-end role-based access and session auditing',
    },
  },
};

export default login;
