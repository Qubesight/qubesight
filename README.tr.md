<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/qubesight-logo-dark.svg">
    <img src="docs/assets/qubesight-logo-light.svg" alt="QubeSight" width="460">
  </picture>
</p>

<p align="center">
  <b>Veritabanı güvenliği, uyumluluk ve gerçek zamanlı gözlemlenebilirlik.</b><br>
  Hangi SQL'i kim, nereden, neye karşı çalıştırdı: görün ve önemli olduğunda haber alın.
</p>

<p align="center">
  <a href="README.md">English</a>
</p>

---

## QubeSight nedir?

QubeSight, kendi sunucunuzda çalışan, kaynağı açık (source-available) bir **Veri Etkinliği İzleme (DAM)** ve denetim platformudur.
Veritabanı denetim olaylarını birçok kaynaktan toplar (IBM Guardium, syslog, Kafka/Filebeat, Azure Event Hub, AWS Kinesis), her SQL
ifadesini yapısına ayırır ve sonucu milyarlarca satır üzerinde hızlı arama için ClickHouse'ta saklar.

Bu verinin üzerinde güvenlik ve uyumluluk ekiplerine şunları verir:

- **Tespit:** kaba kuvvet, SQL enjeksiyonu, veri ve şema kurcalama, yetki yükseltme, içeriden veri sızdırma ve veritabanı DoS; ayrıca kendi `DB_ALERT` kurallarınız.
- **İnceleme:** panolar, raporlar ve kişi bazında oturum, sorgu, kaynak ve ihlal **Mindmap**'i.
- **Kanıt:** denetçi sorularına canlı kanıtla cevap veren **Güvence Merkezi** ("Müşteri verisine kim erişti?", "Parola ilkesi uygulanıyor mu?", "Yedekler doğrulanıyor mu?").

Tek komutla kurulur; tek sunucuda ya da yüksek erişilebilirlikli küme olarak çalışır; imzalı yamalarla kesintisiz güncellenir.

## Sürümler

| | **Community** | **Enterprise** |
|---|---|---|
| Fiyat | Ücretsiz | İzlenen veritabanı başına yıllık abonelik |
| Veritabanı sayısı / log hacmi | Sınırsız | Lisanslı veritabanı sayısı (alım hiçbir zaman durmaz) |
| Toplama, panolar, raporlar, etkileşimli inceleme, Sor | ✓ | ✓ |
| E-posta ve webhook ile alarm | ✓ | ✓ |
| Yerel kullanıcılar, MFA, LDAP girişi | ✓ | ✓ |
| Elle Guardium arşiv geri yükleme, kural tabanlı hassas veri keşfi | ✓ | ✓ |
| Şifreli yedek ve geri yükleme, aynı sunucuda kilitli arşiv | ✓ | ✓ |
| HA küme, felaket kurtarma, ayrı kilitli depo | — | ✓ |
| SSO (OIDC), görev ayrılığı | — | ✓ |
| Zamanlanmış rapor teslimi ve uyumluluk paketleri | — | ✓ |
| Slack / Teams / PagerDuty / syslog kanalları, kaynak sessizlik bekçisi | — | ✓ |
| Guardium otomasyonu (günlük geri yükleme, anlık sağlık, ajan/politika yönetimi) | — | ✓ |
| Etkin veritabanı taraması, yetki envanteri, veri maskeleme, bulguların asistan incelemesi | — | ✓ |
| Denetim dışa aktarımı ve imzalı kanıt paketi, bulut alımı, değişiklik bileti uzlaştırma | — | ✓ |
| Kendi büyük modeliniz, MCP sunucusu, ajanlar, akışlar ve otomasyonlar, kişi biletleri | — | ✓ |
| Güncelleme kanalından otomatik güncelleme (varsayılan ilke: bildir) | ✓ | ✓ |

Enterprise özellikleri bir lisans dosyası yüklendiğinde açılır (*Ayarlar → Lisans*); aynı sayfa bu karşılaştırmayı da gösterir. Denetim
yalnız menüde değil sunucuda yapılır. Ayrıntı: [docs/EDITIONS.md](docs/EDITIONS.md).

**Resmî paket, QubeSight'ı edinmenin varsayılan yoludur:** ücretsizdir, Community olarak çalışır ve bir lisans anahtarı Enterprise'ı
yaklaşık bir dakikada açar (lisanslar istek üzerine verilir, örneğin 30 günlük Enterprise lisansı:
[buradan isteyin](https://qubesight.io/tr/iletisim/?topic=enterprise-licence)). Resmî paket güncelleme kanalından kendini de günceller.
**Kaynaktan derleme, kodu incelemek ya da değiştirmek isteyenler içindir** ve Community sürümünü verir; Enterprise özellikleri resmî
derlemededir. Kaynaktan derlenen kurulum, *Ayarlar → Lisans* ekranından resmî derlemeye geçebilir: veriler ve ayarlar korunur
(veritabanı şeması ortaktır).

## Hızlı başlangıç

Çoğu kişi **resmî paketi** kullanmalıdır (ücretsiz, Community olarak çalışır; lisans anahtarı Enterprise'ı yaklaşık bir dakikada açar).
Aşağıdaki adımlar kaynak ağacından derler.

**Gereksinimler:** Docker Engine ve Docker Compose v2 kurulu bir Linux sunucu (ya da Docker Desktop), en az 6 GB boş RAM ve yaklaşık 10 GB
disk. Tarayıcı kurulumu için Node.js 20 ya da daha yenisi de gerekir.

```bash
git clone https://github.com/Qubesight/qubesight.git qubesight
cd qubesight
npm run setup
```

`npm run setup` tek kullanımlık bir bağlantı yazdırır ve `https://<sunucu>:3000` adresinde adım adım bir kurulum sihirbazı açar:
sistem denetimi, yönetici hesabı, ağ ve portlar, bileşenler, **beklenen saniyedeki olay sayısı** (CPU, RAM ve diski sizin için boyutlar).
Bittiğinde QubeSight aynı adreste açılır. Komut satırından: `./install.sh` (sorusuz kurulum: `./install.sh --yes --expected-tps 5000`).

Kurulumdan sonra:

| Uç | Adres |
|---|---|
| Web arayüzü | `https://<sunucu>:3000` (varsayılan kendinden imzalı; *Ayarlar → GUI Sertifikası* ile kendi sertifikanızı yükleyin) |
| REST API | `https://<sunucu>:8085`, OpenAPI belgesi `/apidocs` adresinde |
| Syslog alımı | `<sunucu>:5140/tcp` |
| Kafka alımı (Filebeat) | `<sunucu>:9092` |
| SNMP tuzakları | `<sunucu>:162/udp` |

Geliştirme için: `make build` (control-plane, worker, kurulum sihirbazı ve arayüz), `make check`, `make test-unit`. Ayrıntı: [CONTRIBUTING.md](CONTRIBUTING.md).

## Belgeler

Kılavuzların çoğu şimdilik Türkçedir. [Belge dizininden](docs/README.md) başlayın.

| Kılavuz | Konu |
|---|---|
| [INSTALL](docs/INSTALL.md) | Kurulum yolları, HTTPS sertifikası, bilinen sınırlar, sorun giderme |
| [EDITIONS](docs/EDITIONS.md) | Community ve Enterprise farkı |
| [PATCHING](docs/PATCHING.md) | Kesintisiz imzalı yamalar ve geri alma |
| [ASSURANCE_CENTER](docs/ASSURANCE_CENTER.md) | Kimlik, hassas veri, alarm, bütünlük, kanıt paketleri |
| [GUARDIUM_LIVE](docs/GUARDIUM_LIVE.md) · [GUARDIUM_HEALTH](docs/GUARDIUM_HEALTH.md) | Guardium canlı akış, arşiv geri yükleme ve sağlık izleme |
| [IMMUTABLE_ARCHIVE](docs/IMMUTABLE_ARCHIVE.md) · [DATA_LIFECYCLE](docs/DATA_LIFECYCLE.md) | Sıcak/soğuk katman, nesne kilidi, saklama, disk koruması |
| [SSO](docs/SSO.md) · [MFA](docs/MFA.md) · [KAFKA_AUTH](docs/KAFKA_AUTH.md) | Kimlik doğrulama ve aktarım güvenliği |

## Güvenlik

Açıkları herkese açık bir issue yerine özel olarak bildirin: [SECURITY.md](SECURITY.md).

## Lisans

Community sürümü [Business Source License 1.1](LICENSE) altında kaynağı açıktır (source-available). Lisans veren FK Labs LLC'dir.
Kuruluşunuz içinde üretimde kullanmak ücretsizdir. Satmak, barındırılan hizmet olarak sunmak, başkalarına satılan bir ürüne gömmek
ya da lisans denetimlerini aşmak yasaktır. Her sürüm, yayımından dört yıl sonra Apache License 2.0'a (Change License) dönüşür. Enterprise
özellikleri FK Labs LLC'den ticari bir lisans anahtarı gerektirir.

Üçüncü taraf yazılımlar kendi lisansları altındadır ve yazılı kaynak teklifleriyle birlikte
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) dosyasında listelenir. QubeSight dil modeli göndermez ve indirmez; isteğe bağlı yerel asistan için
kendi GGUF modelinizi yüklerseniz o modelin kendi lisansı sizinle modelin yayıncısı arasında geçerlidir.
