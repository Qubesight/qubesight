// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// login - Turkish fragment (src/app/login/page.tsx).
const login = {
  login: {
    brand: {
      tagline: 'Kurumsal Veritabanı Güvenliği, Uyumluluk ve Gerçek Zamanlı Gözlemlenebilirlik',
      stepMonitor: 'İzle',
      stepDetect: 'Tespit et',
      stepRespond: 'Müdahale et',
    },
    card: {
      title: "QubeSight'a giriş",
    },
    form: {
      username: 'Kullanıcı adı',
      usernamePlaceholder: 'Kullanıcı adı',
      password: 'Parola',
      submit: 'Giriş yap',
      verifying: 'Doğrulanıyor...',
    },
    divider: {
      or: 'veya',
    },
    errors: {
      missingCredentials: 'Lütfen kullanıcı adı ve parolanızı giriniz.',
      authFailed: 'Kimlik doğrulama başarısız oldu.',
      codes: {
        invalid_credentials: 'Kullanıcı adı ya da parola hatalı.',
        too_many_attempts: 'Bu adresten çok sayıda hatalı giriş denemesi yapıldı. Birkaç dakika sonra yeniden deneyin.',
        account_locked: 'Çok sayıda hatalı deneme nedeniyle hesap geçici olarak kilitlendi. Daha sonra deneyin ya da bir erişim yöneticisine başvurun.',
        account_disabled: 'Bu hesap devre dışı.',
        directory_unavailable: 'Dizin servisine (LDAP) ulaşılamıyor.',
        local_login_disabled: 'LDAP etkinken yalnız yönetici ve erişim yöneticisi yerel parolayla girebilir. Dizin hesabınızla girin.',
        no_role_mapped: 'Dizin hesabınız hiçbir QubeSight rolüyle eşlenmemiş.',
        mfa_invalid_code: 'Doğrulama kodu hatalı ya da daha önce kullanılmış.',
        mfa_challenge_expired: 'Doğrulama süresi doldu. Parolanızla yeniden girin.',
        mfa_unavailable: 'İki adımlı doğrulama geçici olarak kullanılamıyor. Biraz sonra yeniden deneyin.',
        login_unavailable: 'Giriş geçici olarak yapılamıyor (hesap kaydı okunamadı). Biraz sonra yeniden deneyin.',
      },
    },
    firstLogin: {
      awsTitle: 'İlk giriş: parolalar AWS Secrets Manager\'da',
      awsIntro: 'admin ve accessmgr parolaları bu sunucu ilk açılırken üretildi; bir kopyası yalnızca sizin AWS hesabınızda saklanıyor.',
      awsStep1: 'AWS konsolunda CloudFormation → bu yığın → Çıktılar (Outputs) sekmesini açın.',
      awsStep2: 'AdminSecretConsole bağlantısına tıklayın ve “Retrieve secret value” düğmesine basın.',
      awsStep3: 'admin olarak girin; ilk girişte yeni bir parola belirlemeniz istenir.',
      awsNote: 'Yedek parolasını (backup_passphrase) kendi parola kasanızda saklayın: sunucu tümden kaybolursa yedekler yalnızca onunla açılır.',
      azureTitle: "İlk giriş: parolalar Azure Key Vault'ta",
      azureIntro: "admin ve accessmgr parolaları bu sunucu ilk açılırken üretildi; bir kopyası yalnızca sizin Azure aboneliğinizdeki Key Vault'ta saklanıyor.",
      azureStep1: 'Azure portalında bu dağıtımın kaynak grubunu açın; Çıktılar (Outputs) bölümündeki keyVaultName değerine bakın.',
      azureStep2: 'Key Vault → Gizli diziler (Secrets) → qubesight-initial-credentials → geçerli sürüm → “Gizli değeri göster” (Show Secret Value).',
      azureStep3: 'admin olarak girin; ilk girişte yeni bir parola belirlemeniz istenir.',
      azureNote: 'Yedek parolasını (backup_passphrase) kendi parola kasanızda saklayın: sunucu tümden kaybolursa yedekler yalnızca onunla açılır.',
    },
    footer: {
      securityNotice: 'Uçtan uca rol tabanlı erişim ve oturum denetimi',
    },
  },
};

export default login;
