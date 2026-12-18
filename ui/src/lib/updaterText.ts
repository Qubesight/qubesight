// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Update service (updater) error texts are in English and the service knows a single language. So that these do not appear as English fragments
// inside a Turkish sentence in the Turkish UI: known messages are translated to Turkish; technical detail that cannot be translated is shown as a separate
// quoted detail after a translated lead-in sentence. In the English UI the text stays as is.

type Rule = [RegExp, (m: RegExpMatchArray) => string];

// Tail of a raw internal error ("...: <driver/command output>"): not translated, given in quotes.
const q = (s: string | undefined) => (s ? ` “${s}”` : '');

// "Update infrastructure" messages (single-server drivers in internal/updater/infra*.go, cluster steps in internal/api/infra_*): the component names that appear in
// "<Component> could not be stopped" style messages. A new step (a new component, for example MinIO) is covered by adding its name HERE; a message of a new shape
// needs one rule in the INFRA block of RULES. After either, regenerate the fixture and run the checks:
//   (cd cmd/control-plane && QS_UPDATE_FIXTURES=1 go test ./internal/locaudit/staticscan -run UpdaterMessages) && node ui/scripts/fix133-ui.test.cjs
const INFRA_COMPONENTS = ['ClickHouse', 'Redpanda', 'Vector', 'MinIO', 'Patroni', 'etcd', 'Keeper', 'keepalived'];
const INFRA = INFRA_COMPONENTS.join('|');
const infraVerb: Record<string, string> = { probed: 'yoklanamadı', stopped: 'durdurulamadı', started: 'başlatılamadı', recreated: 'yeniden oluşturulamadı' };
// a message that carries an earlier English error as its lead ("<error> (the previous gateway ...)") translates the lead too when it can
const lead = (s: string) => updaterTextTR(s) ?? q(s);

const RULES: Rule[] = [
  [/^an internal error occurred; see the update service log$/, () => 'Beklenmeyen bir iç hata oluştu; ayrıntı güncelleme servisinin günlüğünde.'],
  [/^internal error: (.*)$/, (m) => `Beklenmeyen bir iç hata oluştu:${q(m[1])}`],
  [/^Beklenmeyen hata:\s*(.*)$/, (m) => `Beklenmeyen hata:${q(m[1])}`],
  [/^The signed record of the infrastructure images in this patch was not accepted:\s*(.*)$/, (m) => `Bu yamadaki altyapı imajlarının imzalı kaydı kabul edilmedi:${q(m[1])}`],
  [/^The signed record of the infrastructure images could not be kept:\s*(.*)$/, (m) => `Altyapı imajlarının imzalı kaydı saklanamadı:${q(m[1])}`],
  [/^not staged$/, () => 'İndirilmemiş.'],
  [/^the signed archive from the update channel was not staged on this server \(.*\); show the preview again$/, () => 'İmzalı arşiv güncelleme kanalından bu sunucuya indirilmemiş (önizleme arşivi sunmuştu ama indirme yapılmadı); önizlemeyi yeniden gösterin.'],
  [/^the rollback was interrupted repeatedly; manual intervention is needed$/, () => 'Geri alma birkaç kez yarıda kesildi; elle müdahale gerekiyor.'],
  [/^docker daemon is not reachable: (.*)$/, (m) => `Docker hizmetine ulaşılamıyor:${q(m[1])}`],
  [/^docker compose is not available: (.*)$/, (m) => `Docker Compose kullanılamıyor:${q(m[1])}`],
  [/^the installed release changed from (\S+) to (\S+) since the run was planned$/, (m) => `Güncelleme planlandıktan sonra kurulu sürüm değişti (${m[1]} → ${m[2]}).`],
  [/^only (\d+) MiB are free in the updater state directory; at least (\d+) MiB are required$/, (m) => `Güncelleme servisinin çalışma dizininde yalnızca ${m[1]} MiB boş yer var; en az ${m[2]} MiB gerekiyor.`],
  [/^reading the compose project: (.*)$/, (m) => `Compose projesi okunamadı:${q(m[1])}`],
  [/^service (\S+) is not part of this installation \(compose project (\S+)\)$/, (m) => `${m[1]} servisi bu kurulumun parçası değil (compose projesi ${m[2]}).`],
  [/^(\S+) is not healthy; fix it before updating$/, (m) => `${m[1]} sağlıklı değil; güncellemeden önce düzeltin.`],
  [/^the gateway is required for a zero-downtime UI\/API update but is not configured$/, () => 'Kesintisiz arayüz/API güncellemesi için ön kapı (gateway) gerekir ama yapılandırılmamış.'],
  [/^the gateway is not reachable \((.*)\); the UI and API cannot be switched without it$/, (m) => `Ön kapıya (gateway) ulaşılamıyor; onsuz arayüz ve API geçişi yapılamaz.${q(m[1])}`],
  [/^service (\S+) is not running$/, (m) => `${m[1]} servisi çalışmıyor.`],
  [/^service (\S+) runs (\d+) replicas; the gateway switches exactly one$/, (m) => `${m[1]} servisi ${m[2]} kopya çalıştırıyor; ön kapı tam olarak bir kopyaya geçirir.`],
  [/^every service already runs the images of this patch$/, () => 'Her servis zaten bu yamanın imajlarını çalıştırıyor.'],
  [/^the earlier image of (\S+) is unknown$/, (m) => `${m[1]} servisinin önceki imajı bilinmiyor.`],
  [/^the earlier image of (\S+) \((\S+)\) is no longer on this host: (.*)$/, (m) => `${m[1]} servisinin önceki imajı (${m[2]}) artık bu sunucuda yok.${q(m[3])}`],
  [/^the metadata database is not available for a backup$/, () => 'Metadata veritabanı yedek için kullanılamıyor.'],
  [/^pg_dump: (.*)$/, (m) => `Veritabanı yedeği (pg_dump) alınamadı:${q(m[1])}`],
  [/^the metadata dump does not validate: (.*)$/, (m) => `Metadata yedeği doğrulanamadı:${q(m[1])}`],
  [/^the metadata dump is empty$/, () => 'Metadata yedeği boş.'],
  [/^copying the dump: (.*)$/, (m) => `Yedek kopyalanamadı:${q(m[1])}`],
  [/^snapshot of (.+?): (.*)$/, (m) => `${m[1]} anlık görüntüsü alınamadı:${q(m[2])}`],
  [/^no manifest for this run$/, () => 'Bu çalıştırma için bildirim dosyası yok.'],
  [/^the staged package changed before its images were loaded: (.*)$/, (m) => `Hazırlanan paket imajlar yüklenmeden önce değişti:${q(m[1])}`],
  [/^docker load (\S+): (.*)$/, (m) => `${m[1]} imaj arşivi yüklenemedi:${q(m[2])}`],
  [/^image (\S+) was not loaded: (.*)$/, (m) => `${m[1]} imajı yüklenemedi:${q(m[2])}`],
  [/^image (\S+) is built for (\S+) but this host runs (\S+)$/, (m) => `${m[1]} imajı ${m[2]} için derlenmiş, bu sunucu ${m[3]} çalıştırıyor.`],
  [/^image (\S+) is not available: (.*)$/, (m) => `${m[1]} imajı bulunamadı:${q(m[2])}`],
  [/^a schema change needs the control-plane image$/, () => 'Şema değişikliği için control-plane imajı gerekir.'],
  [/^schema migration failed \(.*\): (.*)$/, (m) => `Şema geçişi başarısız oldu (geçişler işlemseldir; yarım adımla veritabanı değişmedi):${q(m[1])}`],
  [/^the migration runner returned no result: (.*)$/, (m) => `Şema geçiş aracı sonuç döndürmedi:${q(m[1])}`],
  [/^schema is at version (\d+) after migrating but the patch promises (\d+)$/, (m) => `Geçişten sonra şema ${m[1]}. sürümde; yama ${m[2]}. sürümü vaat ediyor.`],
  [/^updating \.env: (.*)$/, (m) => `.env güncellenemedi:${q(m[1])}`],
  [/^the compose project does not validate with the new image references: (.*)$/, (m) => `Compose projesi yeni imaj başvurularıyla doğrulanamadı:${q(m[1])}`],
  [/^the gateway cannot be reached to verify its routing: (.*)$/, (m) => `Ön kapının yönlendirmesi doğrulanamadı, ulaşılamıyor:${q(m[1])}`],
  [/^the gateway still routes by replica name after the update \(mode "?(.*?)"?\)$/, () => 'Güncellemeden sonra ön kapı hâlâ kopya adıyla yönlendiriyor.'],
  [/^the gateway reports (\S+) unhealthy after the update$/, (m) => `Güncellemeden sonra ön kapı ${m[1]} servisini sağlıksız bildiriyor.`],
  [/^(\S+) still has a replica on the previous image \((\S+)\)$/, (m) => `${m[1]} servisinin bir kopyası hâlâ önceki imajda (${m[2]}).`],
  [/^(\S+) has no healthy replica on the new image$/, (m) => `${m[1]} servisinin yeni imajda sağlıklı kopyası yok.`],
  [/^(\S+) became unhealthy after the update$/, (m) => `${m[1]} güncellemeden sonra sağlıksız oldu.`],
  [/^stopping (\S+): (.*)$/, (m) => `${m[1]} durdurulamadı:${q(m[2])}`],
  [/^removing (\S+): (.*)$/, (m) => `${m[1]} kaldırılamadı:${q(m[2])}`],
  [/^pointing the gateway at the running (\S+) replica: (.*)$/, (m) => `Ön kapı çalışan ${m[1]} kopyasına yönlendirilemedi:${q(m[2])}`],
  [/^starting the new (\S+) replica: (.*)$/, (m) => `Yeni ${m[1]} kopyası başlatılamadı:${q(m[2])}`],
  [/^the new (\S+) replica is (\S+) \(it cannot become healthy\): (.*)$/, (m) => `Yeni ${m[1]} kopyası ${m[2]} durumunda (sağlıklı olamıyor):${q(m[3])}`],
  [/^the new (\S+) replica did not pass its readiness probe: (.*)$/, (m) => `Yeni ${m[1]} kopyası hazırlık denetimini geçemedi:${q(m[2])}`],
  [/^could not read the version of the new (\S+) replica: (.*)$/, (m) => `Yeni ${m[1]} kopyasının sürümü okunamadı:${q(m[2])}`],
  [/^the new (\S+) replica reports version (\S+), the patch declares (\S+)$/, (m) => `Yeni ${m[1]} kopyası ${m[2]} sürümünü bildiriyor; yama ${m[3]} diyor.`],
  [/^no ready (\S+) replica to check$/, (m) => `Denetlenecek hazır ${m[1]} kopyası yok.`],
  [/^no ready (\S+) replica to switch to$/, (m) => `Geçilecek hazır ${m[1]} kopyası yok.`],
  [/^redpanda is not available$/, () => 'Redpanda (Kafka) kullanılamıyor.'],
  [/^redpanda is not ready$/, () => 'Redpanda (Kafka) hazır değil.'],
  [/^the new worker did not join the Kafka consumer group: (.*)$/, (m) => `Yeni worker Kafka tüketici grubuna katılmadı:${q(m[1])}`],
  [/^writing the gateway routing: (.*)$/, (m) => `Ön kapı yönlendirmesi yazılamadı:${q(m[1])}`],
  [/^refusing to retire the old (\S+) replica: no replica on the new image is running$/, (m) => `Eski ${m[1]} kopyası emekli edilmedi: yeni imajda çalışan kopya yok.`],
  [/^recreating (\S+): (.*)$/, (m) => `${m[1]} yeniden oluşturulamadı:${q(m[2])}`],
  [/^the new (\S+) container is (\S+): (.*)$/, (m) => `Yeni ${m[1]} konteyneri ${m[2]} durumunda:${q(m[3])}`],
  [/^starting the updater hand-over: (.*)$/, (m) => `Güncelleme servisinin devri başlatılamadı:${q(m[1])}`],
  [/^the updater hand-over did not happen within 3 minutes$/, () => 'Güncelleme servisinin devri 3 dakika içinde gerçekleşmedi.'],
  [/^restoring \.env: (.*)$/, (m) => `.env geri yüklenemedi:${q(m[1])}`],
  [/^restoring release record: (.*)$/, (m) => `Sürüm kaydı geri yüklenemedi:${q(m[1])}`],
  [/^restarting the previous (\S+) image: (.*)$/, (m) => `Önceki ${m[1]} imajı yeniden başlatılamadı:${q(m[2])}`],
  [/^aborted by the operator$/, () => 'Operatör tarafından durduruldu.'],
  [/^the run is already committed; use rollback instead$/, () => 'Güncelleme zaten onaylandı; bunun yerine geri alma kullanın.'],
  [/^timed out after (\S+) waiting for (.+?) \((.*)\)$/, (m) => `${m[2]} beklenirken ${m[1]} sonra zaman aşımına uğradı.${q(m[3])}`],
  [/^unknown step "?(.*?)"?$/, (m) => `Bilinmeyen adım: ${m[1]}.`],
  [/^another update is already running$/, () => 'Başka bir güncelleme zaten sürüyor.'],
  [/^patch .* is being applied right now$/, () => 'Bu yama şu anda uygulanıyor.'],
  [/^there is no earlier release to return to$/, () => 'Dönülecek önceki bir sürüm yok.'],
  [/^the last patch declared that it cannot be rolled back automatically$/, () => 'Son yama kendisinin otomatik geri alınamayacağını bildirdi.'],
  [/^the installation was changed outside the updater .*$/, () => 'Kurulum güncelleme servisi dışında değiştirilmiş; otomatik geri alma bu değişikliğin üzerine yazabilirdi.'],
  [/^gateway admin endpoint is not configured$/, () => 'Ön kapı yönetim uç noktası yapılandırılmamış.'],
  [/^gateway did not apply the routing change: (.*)$/, (m) => `Ön kapı yönlendirme değişikliğini uygulamadı:${q(m[1])}`],
  [/^not enough free space for a (\d+) MiB package \((\d+) MiB needed, (\d+) MiB free\).*$/, (m) => `${m[1]} MiB'lık paket için yeterli boş yer yok (${m[2]} MiB gerekiyor, ${m[3]} MiB boş).`],
  [/^the package exceeds the upload limit$/, () => 'Paket yükleme sınırını aşıyor.'],
  [/^the package of this upload is no longer staged$/, () => 'Bu yüklemenin paketi artık hazırlanmış durumda değil.'],
  [/^offset must be a non-negative integer$/, () => 'Konum negatif olmayan bir tam sayı olmalı.'],
  [/^.*: the manifest changed after it was uploaded$/, () => 'Bildirim dosyası yüklendikten sonra değişti.'],
  [/^.*: .* needs .* that no local .* image has.*install the full patch instead of the delta patch$/, () => 'Bu fark yaması için gereken imaj katmanları bu sunucuda yok; fark yaması yerine tam yamayı kurun.'],
  // ---- upload, patch verification, image archive and log stream messages (Go: internal/updater, internal/patch; ui/scripts/fixtures/updater-messages.json) ----
  [/^a chunk needs a Content-Length$/, () => 'Her parça için Content-Length gerekir.'],
  [/^a newer request for the same upload took over$/, () => 'Aynı yükleme için daha yeni bir istek devraldı.'],
  [/^a valid internal service token is required$/, () => 'Geçerli bir iç servis belirteci gerekir.'],
  [/^base layers of (\S+): (.*)$/, (m) => `${m[1]} temel katmanları okunamadı:${q(m[2])}`],
  [/^config (\S+): invalid diff id "(.*)"$/, (m) => `${m[1]} yapılandırmasında geçersiz diff kimliği: ${m[2]}.`],
  [/^config (\S+): (.*)$/, (m) => `${m[1]} yapılandırması okunamadı:${q(m[2])}`],
  [/^descriptor (\S+) of (\S+) holds neither a config nor manifests$/, (m) => `${m[2]} içindeki ${m[1]} tanımlayıcısı ne yapılandırma ne de bildirim içeriyor.`],
  [/^descriptor (\S+): (.*)$/, (m) => `${m[1]} tanımlayıcısı okunamadı:${q(m[2])}`],
  [/^docker logs: (.*)$/, (m) => `Docker günlükleri alınamadı:${q(m[1])}`],
  [/^exec needs a command$/, () => 'Çalıştırmak için bir komut gerekir.'],
  [/^expected MAJOR\.MINOR\.PATCH, got\s*(.*)$/, (m) => `Sürüm ANA.ARA.YAMA biçiminde olmalı; gelen:${q(m[1])}`],
  [/^external infrastructure entry "(.*)" must look like ROLE=CONTAINER$/, (m) => `Dış altyapı girdisi “${m[1]}” ROL=KONTEYNER biçiminde olmalı.`],
  [/^external infrastructure role "(.*)" is not one of (.*)$/, (m) => `Dış altyapı rolü “${m[1]}” şunlardan biri değil:${q(m[2])}`],
  [/^gateway admin: (.*)$/, (m) => `Ön kapı yönetim uç noktası hata verdi:${q(m[1])}`],
  [/^gateway is at generation (\d+), want (\d+)$/, (m) => `Ön kapı ${m[1]}. nesilde; ${m[2]}. nesil bekleniyordu.`],
  [/^handing over to the new updater$/, () => 'Yeni güncelleme servisine devrediliyor.'],
  [/^index\.json: (.*)$/, (m) => `index.json okunamadı:${q(m[1])}`],
  [/^invalid JSON body$/, () => 'Geçersiz JSON gövdesi.'],
  [/^invalid (container id|container name|env entry|environment key|image tag|patch id|repository|run id|service name|replica count|image reference)(?: "([^"]*)"| (\S+))?(?: for (.*))?$/, (m) => {
    const what: Record<string, string> = { 'container id': 'konteyner kimliği', 'container name': 'konteyner adı', 'env entry': 'ortam girdisi', 'environment key': 'ortam anahtarı', 'image tag': 'imaj etiketi', 'patch id': 'yama kimliği', repository: 'depo', 'run id': 'çalıştırma kimliği', 'service name': 'servis adı', 'replica count': 'kopya sayısı', 'image reference': 'imaj başvurusu' };
    const val = m[2] ?? m[3];
    return `Geçersiz ${what[m[1]]}${val ? `: ${val}` : ''}${m[4] ? ` (${m[4]} için)` : ''}.`;
  }],
  [/^invalid environment value for (.*)$/, (m) => `${m[1]} için geçersiz ortam değeri.`],
  [/^invalid private key$/, () => 'Geçersiz özel anahtar.'],
  [/^layer file (\S+) is shared by layers with different diff ids$/, (m) => `${m[1]} katman dosyası farklı diff kimlikli katmanlarca paylaşılıyor.`],
  [/^layer (\S+): (.*)$/, (m) => `${m[1]} katmanı okunamadı:${q(m[2])}`],
  [/^log stream size limit reached$/, () => 'Günlük akışı boyut sınırına ulaştı.'],
  [/^logs can be streamed only for the product's services$/, () => 'Günlükler yalnızca ürünün kendi servisleri için akıtılabilir.'],
  [/^manifest\.json: (.*)$/, (m) => `manifest.json okunamadı:${q(m[1])}`],
  [/^no data arrived within the idle timeout; the upload was paused$/, () => 'Boşta kalma süresi içinde veri gelmedi; yükleme duraklatıldı.'],
  [/^no such run$/, () => 'Böyle bir çalıştırma yok.'],
  [/^no such staged patch$/, () => 'Böyle bir hazırlanmış yama yok.'],
  [/^not a base64 Ed25519 (private|public) key$/, (m) => `Base64 biçiminde bir Ed25519 ${m[1] === 'private' ? 'özel' : 'açık'} anahtarı değil.`],
  [/^not enough free space for a (\d+) MiB package \((\d+) MiB free\)$/, (m) => `${m[1]} MiB'lık paket için yeterli boş yer yok (${m[2]} MiB boş).`],
  [/^not found$/, () => 'Bulunamadı.'],
  [/^parse docker inspect: (.*)$/, (m) => `docker inspect çıktısı okunamadı:${q(m[1])}`],
  [/^patch: a base layer of the delta patch is not available on this host$/, () => 'Fark yamasının bir temel katmanı bu sunucuda yok; tam yamayı kurun.'],
  [/^patch: manifest signature verification failed$/, () => 'Yama bildiriminin imzası doğrulanamadı.'],
  [/^patch: not applicable to the installed release$/, () => 'Yama kurulu sürüme uygulanamıyor.'],
  [/^patch: package SHA-256 does not match the expected value$/, () => 'Paketin SHA-256 değeri beklenen değerle eşleşmiyor.'],
  [/^patch: package carries no signature$/, () => 'Pakette imza yok.'],
  [/^patch: package exceeds the size limit$/, () => 'Paket boyut sınırını aşıyor.'],
  [/^patch: payload digest does not match the signed manifest$/, () => 'Yük özeti imzalı bildirimle eşleşmiyor.'],
  [/^patch: signature key has been revoked$/, () => 'İmza anahtarı iptal edilmiş.'],
  [/^patch: signature key is not in the trust store$/, () => 'İmza anahtarı güven deposunda yok.'],
  [/^patch: unsupported or malformed package$/, () => 'Desteklenmeyen ya da bozuk paket.'],
  [/^patch "(.*?)": (.*)$/, (m) => `“${m[1]}” yaması:${q(m[2])}`],
  [/^payload (\S+) changed while the package was being built$/, (m) => `${m[1]} yükü paket oluşturulurken değişti.`],
  [/^payload (\S+): (.*)$/, (m) => `${m[1]} yükü okunamadı:${q(m[2])}`],
  [/^reading (\S+): (.*)$/, (m) => `${m[1]} okunamadı:${q(m[2])}`],
  [/^revocation record: (.*)$/, (m) => `İptal kaydı okunamadı:${q(m[1])}`],
  [/^saving the local image (\S+): (.*)$/, (m) => `${m[1]} yerel imajı kaydedilemedi:${q(m[2])}`],
  [/^step skipped$/, () => 'Adım atlandı.'],
  [/^tail must be a non-negative integer$/, () => 'Son satır sayısı negatif olmayan bir tam sayı olmalı.'],
  [/^the Docker daemon is not reachable$/, () => 'Docker hizmetine ulaşılamıyor.'],
  [/^the archive has no image tagged (\S+)$/, (m) => `Arşivde ${m[1]} etiketli imaj yok.`],
  [/^the chunk differs from the bytes already received at that offset$/, () => 'Parça, bu konumda daha önce alınan baytlardan farklı.'],
  [/^the chunk does not match its X-Chunk-SHA256$/, () => 'Parça, X-Chunk-SHA256 değeriyle eşleşmiyor.'],
  [/^the config document (\S+) is missing from (\S+)$/, (m) => `${m[1]} yapılandırma belgesi ${m[2]} içinde yok.`],
  [/^the config document (\S+) of (\S+) is missing from the archive$/, (m) => `${m[2]} için ${m[1]} yapılandırma belgesi arşivde yok.`],
  [/^the descriptor (\S+) of (\S+) is missing from the archive$/, (m) => `${m[2]} için ${m[1]} tanımlayıcısı arşivde yok.`],
  [/^the first bytes of the upload do not match the SHA-256 announced when it was created$/, () => 'Yüklemenin ilk baytları, oluşturulurken bildirilen SHA-256 değeriyle eşleşmiyor.'],
  [/^the log client went away$/, () => 'Günlük istemcisi bağlantıyı kesti.'],
  [/^the patch is being applied$/, () => 'Yama uygulanıyor.'],
  [/^the service has no running container$/, () => 'Servisin çalışan bir konteyneri yok.'],
  [/^the service is not deployed on this node$/, () => 'Servis bu düğümde dağıtılmamış.'],
  [/^the upload is being verified$/, () => 'Yükleme doğrulanıyor.'],
  [/^the upload no longer accepts data$/, () => 'Yükleme artık veri kabul etmiyor.'],
  [/^the upload was cancelled$/, () => 'Yüklemeden vazgeçildi.'],
  [/^the upload was interrupted while the data was being read$/, () => 'Veri okunurken yükleme yarıda kesildi.'],
  [/^there is no active run with this id$/, () => 'Bu kimlikte etkin bir çalıştırma yok.'],
  [/^this updater cannot stream logs$/, () => 'Bu güncelleme servisi günlük akıtamıyor.'],
  [/^too many log streams are open$/, () => 'Çok fazla günlük akışı açık.'],
  [/^trust key (\S+): (.*)$/, (m) => `${m[1]} güven anahtarı okunamadı:${q(m[2])}`],
  [/^unexpected image inspect output "(.*)"$/, (m) => `Beklenmeyen imaj denetim çıktısı:${q(m[1])}`],
  [/^upload "(.*?)": (.*)$/, (m) => `“${m[1]}” yüklemesi:${q(m[2])}`],
  [/^writing (\S+): (.*)$/, (m) => `${m[1]} yazılamadı:${q(m[2])}`],
  [/^(\S+) \(expected (\S+), computed (\S+)\)$/, (m) => `${m[1]} (beklenen ${m[2]}, hesaplanan ${m[3]}).`],
  [/^(\S+) \(key (\S+)\)$/, (m) => `${m[1]} (anahtar ${m[2]}).`],
  [/^(\S+) already exists; refusing to overwrite a signing key$/, (m) => `${m[1]} zaten var; imza anahtarının üzerine yazılmıyor.`],
  [/^(\S+) has no manifest\.json \(not a docker-save archive\)$/, (m) => `${m[1]} içinde manifest.json yok (docker-save arşivi değil).`],
  [/^(\S+) holds (\d+) images \(expected exactly one\)$/, (m) => `${m[1]} ${m[2]} imaj içeriyor (tam olarak bir tane bekleniyordu).`],
  [/^(\S+) is not a docker-save archive of (\S+)$/, (m) => `${m[1]}, ${m[2]} için bir docker-save arşivi değil.`],
  [/^(\S+) lists (\d+) layers but its config has (\d+) diff ids$/, (m) => `${m[1]} ${m[2]} katman listeliyor ama yapılandırması ${m[3]} diff kimliği içeriyor.`],
  [/^(\S+): a chunk may carry at most (\d+) bytes$/, (m) => `${m[1]}: bir parça en çok ${m[2]} bayt taşıyabilir.`],
  [/^(\S+): archive: (.*)$/, (m) => `${m[1]}: arşiv okunamadı:${q(m[2])}`],
  [/^(\S+): entry "(.*)" appears twice$/, (m) => `${m[1]}: “${m[2]}” girdisi iki kez geçiyor.`],
  [/^(\S+): entry "(.*)" is not a regular file$/, (m) => `${m[1]}: “${m[2]}” girdisi sıradan bir dosya değil.`],
  [/^(\S+): entry "(.*)" is not listed in the signed manifest$/, (m) => `${m[1]}: “${m[2]}” girdisi imzalı bildirimde listelenmemiş.`],
  [/^(\S+): expected (\S+) first: (.*)$/, (m) => `${m[1]}: önce ${m[2]} bekleniyordu:${q(m[3])}`],
  [/^(\S+): installed release "(.*)" is not a semantic version$/, (m) => `${m[1]}: kurulu sürüm “${m[2]}” anlamsal bir sürüm numarası değil.`],
  [/^(\S+): installed (\S+) is newer than the maximum (\S+) this patch supports$/, (m) => `${m[1]}: kurulu ${m[2]} sürümü, bu yamanın desteklediği en yüksek ${m[3]} sürümünden yeni.`],
  [/^(\S+): installed (\S+) is older than the minimum (\S+) this patch supports$/, (m) => `${m[1]}: kurulu ${m[2]} sürümü, bu yamanın desteklediği en düşük ${m[3]} sürümünden eski.`],
  [/^(\S+): malformed key id$/, (m) => `${m[1]}: anahtar kimliği bozuk.`],
  [/^(\S+): malformed signature value$/, (m) => `${m[1]}: imza değeri bozuk.`],
  [/^(\S+): manifest has trailing data$/, (m) => `${m[1]}: bildirimin sonunda fazladan veri var.`],
  [/^(\S+): manifest size (\d+)(.*)$/, (m) => `${m[1]}: bildirim boyutu geçersiz (${m[2]})${m[3] ? q(m[3].trim()) : ''}.`],
  [/^(\S+): manifest: (.*)$/, (m) => `${m[1]}: bildirim okunamadı:${q(m[2])}`],
  [/^(\S+): patch is built for (\S+) but this host is (\S+)$/, (m) => `${m[1]}: yama ${m[2]} için derlenmiş, bu sunucu ${m[3]}.`],
  [/^(\S+): patch version (\S+) is the same as the installed (\S+) \(not newer.*$/, (m) => `${m[1]}: yama sürümü ${m[2]}, kurulu ${m[3]} ile aynı (daha yeni değil; eski sürüme geçiş reddedilir). Yeniden derlenen yama yeni bir sürüm numarası taşımalı: sürümü artırıp yeniden derleyin ya da önce geri alıp aynı sürümü yeniden uygulayın.`],
  [/^(\S+): patch version (\S+) is not newer than installed (\S+) \(downgrades are refused\)$/, (m) => `${m[1]}: yama sürümü ${m[2]}, kurulu ${m[3]} sürümünden yeni değil (eski sürüme geçiş reddedilir).`],
  [/^(\S+): payload path "(.*)" escapes the staging directory$/, (m) => `${m[1]}: “${m[2]}” yük yolu hazırlık dizininin dışına çıkıyor.`],
  [/^(\S+): signature algorithm "(.*)"$/, (m) => `${m[1]}: desteklenmeyen imza algoritması “${m[2]}”.`],
  [/^(\S+): signature file: (.*)$/, (m) => `${m[1]}: imza dosyası okunamadı:${q(m[2])}`],
  [/^(\S+): the archive must start with (\S+) \(found "(.*)"\)$/, (m) => `${m[1]}: arşiv ${m[2]} ile başlamalı (bulunan “${m[3]}”).`],
  [/^(\S+): the chunk ended after (\d+) of (\d+) bytes$/, (m) => `${m[1]}: parça ${m[3]} baytın ${m[2]} baytından sonra bitti.`],
  [/^(\S+): the chunk ended early$/, (m) => `${m[1]}: parça erken bitti.`],
  [/^(\S+): the installation was changed outside the updater.*$/, (m) => `${m[1]}: kurulum güncelleme servisi dışında değiştirilmiş; otomatik geri alma bu değişikliğin üzerine yazabilirdi.`],
  [/^(\S+): the last patch declared that it cannot be rolled back automatically$/, (m) => `${m[1]}: son yama kendisinin otomatik geri alınamayacağını bildirdi.`],
  [/^(\S+): the local copy of layer (\S+) hashes to (\S+)$/, (m) => `${m[1]}: ${m[2]} katmanının yerel kopyasının özeti ${m[3]}.`],
  [/^(\S+): the trust store is empty$/, (m) => `${m[1]}: güven deposu boş.`],
  [/^(\S+): there is no earlier release to return to$/, (m) => `${m[1]}: dönülecek önceki bir sürüm yok.`],
  [/^(\S+): unexpected data after the end of the archive$/, (m) => `${m[1]}: arşivin sonundan sonra beklenmeyen veri var.`],
  [/^(\S+): unsafe payload path "(.*)"$/, (m) => `${m[1]}: güvensiz yük yolu “${m[2]}”.`],
  [/^(\S+): (\S+) is listed in the manifest but missing from the archive$/, (m) => `${m[1]}: ${m[2]} bildirimde listelenmiş ama arşivde yok.`],
  [/^(\S+): (\S+) changed after it was verified$/, (m) => `${m[1]}: ${m[2]} doğrulandıktan sonra değişti.`],
  [/^(\S+): (\S+) has an invalid size (\S+)$/, (m) => `${m[1]}: ${m[2]} geçersiz bir boyuta sahip (${m[3]}).`],
  [/^(\S+): (\S+) is (\d+) bytes, manifest says (\d+)$/, (m) => `${m[1]}: ${m[2]} ${m[3]} bayt; bildirim ${m[4]} diyor.`],
  [/^(\S+): (\S+) is (\d+) bytes$/, (m) => `${m[1]}: ${m[2]} ${m[3]} bayt.`],
  [/^(\S+): (\S+) is truncated(?: \((.*)\))?$/, (m) => `${m[1]}: ${m[2]} kesilmiş${m[3] ? ` (${m[3]})` : ''}.`],
  [/^(\S+): (\S+) loaded as (\S+) but the signed manifest says (\S+)$/, (m) => `${m[1]}: ${m[2]} ${m[3]} olarak yüklendi ama imzalı bildirim ${m[4]} diyor.`],
  [/^(\S+): (\S+) now points to (\S+) but the signed manifest says (\S+)$/, (m) => `${m[1]}: ${m[2]} artık ${m[3]} imajını gösteriyor ama imzalı bildirim ${m[4]} diyor.`],
  [/^(\S+): (\S+) was not in the saved image (\S+)$/, (m) => `${m[1]}: ${m[2]}, kaydedilen ${m[3]} imajında yoktu.`],
  [/^(\S+): (\S+) \(expected (\S+), got (\S+)\)$/, (m) => `${m[1]}: ${m[2]} (beklenen ${m[3]}, gelen ${m[4]}).`],
  // Applicability details (patch.ErrIncompatible: "<sentinel>: <detail>"); the detail goes through the SENTINELS path as "X: <detail>".
  [/^(\S+): installed release "(.*)" is not a semantic version$/, (m) => `${m[1]}: kurulu sürüm “${m[2]}” anlamsal sürüm biçiminde değil.`],
  [/^(\S+): installed (\S+) is older than the minimum (\S+) this patch supports$/, (m) => `${m[1]}: kurulu ${m[2]} sürümü, bu yamanın desteklediği en düşük sürümden (${m[3]}) eski.`],
  [/^(\S+): installed (\S+) is newer than the maximum (\S+) this patch supports$/, (m) => `${m[1]}: kurulu ${m[2]} sürümü, bu yamanın desteklediği en yüksek sürümden (${m[3]}) yeni.`],
  [/^(\S+): patch version (\S+) is not newer than installed (\S+) \(downgrades are refused\)$/, (m) => `${m[1]}: yama sürümü ${m[2]}, kurulu ${m[3]} sürümünden yeni değil (sürüm düşürme reddedilir).`],
  [/^(\S+): patch version (\S+) is the same as the installed (\S+) \(not newer; downgrades are refused\)\. A rebuilt patch must carry a new version number: bump the version and build it again, or roll back first to re-apply the same version$/, (m) => `${m[1]}: yama sürümü ${m[2]}, kurulu ${m[3]} ile aynı (daha yeni değil; sürüm düşürme reddedilir). Yeniden derlenen yamanın yeni bir sürüm numarası olmalı: sürümü artırıp yeniden derleyin ya da aynı sürümü yeniden uygulamak için önce geri alın.`],
  [/^(\S+): patch is built for (\S+) but this host is (\S+)$/, (m) => `${m[1]}: yama ${m[2]} için derlenmiş, bu sunucu ${m[3]}.`],
  [/^zstd-compressed layers are not supported$/, () => 'zstd ile sıkıştırılmış katmanlar desteklenmiyor.'],
  // ---- "Update infrastructure" (single server and cluster), the gateway step of a patch (docs/plans/INFRA_UPGRADE_MECHANISM.md, GATEWAY_PATCH_DELIVERY.md) ----
  [new RegExp(`^(${INFRA}) could not be (probed|stopped|started|recreated)(?:: (.*))?$`), (m) => `${m[1]} ${infraVerb[m[2]]}.${q(m[3])}`],
  [new RegExp(`^the old (${INFRA}) could not be started(?:: (.*))?$`), (m) => `Eski ${m[1]} başlatılamadı.${q(m[2])}`],
  [new RegExp(`^(${INFRA}) did not pass the health gate(?:: (.*))?$`), (m) => `${m[1]} sağlık kapısını geçemedi.${q(m[2])}`],
  [new RegExp(`^the (${INFRA}) container (was not found|is not running)$`), (m) => `${m[1]} konteyneri ${m[2] === 'is not running' ? 'çalışmıyor' : 'bulunamadı'}.`],
  [/^the PostgreSQL container is not running$/, () => 'PostgreSQL konteyneri çalışmıyor.'],
  [/^the worker could not be (started|stopped)(?:: (.*))?$/, (m) => `Worker ${m[1] === 'started' ? 'başlatılamadı' : 'durdurulamadı'}.${q(m[2])}`],
  [/^the broker is not running$/, () => 'Aracı (broker) çalışmıyor.'],
  [/^the broker container keeps restarting \((\d+) restarts while waiting\) and does not start: not waiting for it any longer$/, (m) => `Aracı konteyneri sürekli yeniden başlıyor (beklerken ${m[1]} kez) ve açılmıyor; daha fazla beklenmiyor.`],
  [/^the broker container is (\S+) and does not start: not waiting for it any longer$/, (m) => `Aracı konteyneri “${m[1]}” durumunda ve açılmıyor; daha fazla beklenmiyor.`],
  [/^the update service is continuing the interrupted Redpanda job by itself$/, () => 'Güncelleme servisi yarım kalan Redpanda işini şu an kendiliğinden sürdürüyor.'],
  [/^no healthy broker container$/, () => 'Sağlıklı bir aracı (broker) konteyneri yok.'],
  [/^the broker container could not be listed$/, () => 'Aracı konteyneri listelenemedi.'],
  [/^the broker answers without credentials: SASL is not enforced$/, () => 'Aracı kimlik bilgisi olmadan yanıt veriyor: SASL zorunlu kılınmamış.'],
  [/^the Kafka authentication script is not available$/, () => 'Kafka kimlik doğrulama betiği kullanılamıyor.'],
  [/^kafka-auth\.sh failed(?:: (.*))?$/, (m) => `kafka-auth.sh başarısız oldu.${q(m[1])}`],
  [/^the ACLs of the service users were not created$/, () => 'Servis kullanıcılarının ACL kuralları oluşturulmadı.'],
  [/^the user list could not be read(?:: (.*))?$/, (m) => `Kullanıcı listesi okunamadı.${q(m[1])}`],
  [/^the user (\S+) was not created$/, (m) => `${m[1]} kullanıcısı oluşturulmadı.`],
  [/^the topic list could not be read(?:: (.*))?$/, (m) => `Konu listesi okunamadı.${q(m[1])}`],
  [/^the topic (\S+) is not on the (new )?broker$/, (m) => `${m[1]} konusu ${m[2] ? 'yeni ' : ''}aracıda yok.`],
  [/^the topic (\S+) could not be created(?:: (.*))?$/, (m) => `${m[1]} konusu oluşturulamadı.${q(m[2])}`],
  [/^ingest could not be held \(events must wait at the source while ClickHouse is down\)(?:: (.*))?$/, (m) => `Log alımı beklemeye alınamadı (ClickHouse kapalıyken olaylar kaynakta beklemeli).${q(m[1])}`],
  [/^the replication queue or running mutations did not settle in time$/, () => 'Çoğaltma kuyruğu ve süren mutasyonlar zamanında tamamlanmadı.'],
  [/^the data directory could not be renamed(?:: (.*))?$/, (m) => `Veri dizininin adı değiştirilemedi.${q(m[1])}`],
  [/^the old data directory could not be renamed back(?:: (.*))?$/, (m) => `Eski veri dizininin adı geri verilemedi.${q(m[1])}`],
  [/^the new data directory could not be prepared(?:: (.*))?$/, (m) => `Yeni veri dizini hazırlanamadı.${q(m[1])}`],
  [/^the new data directory could not be prepared \(data-init\)(?:: (.*))?$/, (m) => `Yeni veri dizini hazırlanamadı (data-init).${q(m[1])}`],
  [/^the new data directory could not be set aside(?:: (.*))?$/, (m) => `Yeni veri dizini kenara alınamadı.${q(m[1])}`],
  [/^the data directory is outside the install directory$/, () => 'Veri dizini kurulum dizininin dışında.'],
  [/^the data directory (\S+) is outside the install directory$/, (m) => `${m[1]} veri dizini kurulum dizininin dışında.`],
  [/^the data directory (\S+) does not exist$/, (m) => `${m[1]} veri dizini yok.`],
  [/^mount "(.*)" is not under the install directory$/, (m) => `“${m[1]}” bağlama noktası kurulum dizininin altında değil.`],
  [/^(\S+) is missing or unsafe in \.env$/, (m) => `${m[1]}, .env dosyasında yok ya da güvenli değil.`],
  [/^the edited compose file does not validate(?:: (.*))?$/, (m) => `Düzenlenen compose dosyası doğrulanamadı.${q(m[1])}`],
  [/^the log end of filebeat-db-logs could not be read(?:: (.*))?$/, (m) => `filebeat-db-logs konumu okunamadı.${q(m[1])}`],
  [/^Filebeat senders are still writing to Kafka \((\d+) events were written to filebeat-db-logs within (\S+)\): the Kafka port was closed \(published on 127\.0\.0\.1 only\), so what writes is a sender on this server itself or a port that could not be closed\. Taking the permission away would lose events, so no ACL was touched\. Stop that sender \(events wait in its own files and are sent afterwards\) and start the job again; the port is opened again and Vector started\. No event was lost$/,
    (m) => `Filebeat göndericileri hâlâ Kafka'ya yazıyor (filebeat-db-logs içine ${m[2]} içinde ${m[1]} olay yazıldı): Kafka portu kapatıldı (yalnız 127.0.0.1'de yayınlanıyor), yani yazan bu sunucunun kendisindeki bir gönderici ya da kapatılamayan bir yol. Yetkiyi geri almak olay kaybettirir, bu yüzden ACL'ye dokunulmadı. O göndericiyi durdurun (olaylar kendi dosyasında bekler, sonra gönderilir) ve işi yeniden başlatın; port yeniden açılır, Vector başlar. Hiçbir olay kaybolmadı.`],
  [/^Redpanda could not be recreated on its configured address \(the Kafka port is still closed to outside senders\)(?:: ([^]*))?$/, (m) => `Redpanda yapılandırılmış adresinde yeniden başlatılamadı (Kafka portu dış göndericilere hâlâ kapalı).${q(m[1])}`],
  [/^the Kafka port could not be closed to outside senders \(Redpanda could not be recreated\)(?:: ([^]*))?$/, (m) => `Kafka portu dış göndericilere kapatılamadı (Redpanda yeniden başlatılamadı).${q(m[1])}`],
  [/^the broker did not become healthy after its Kafka port was closed to outside senders(?:: ([^]*))?$/, (m) => `Kafka portu dış göndericilere kapatıldıktan sonra araç sağlıklı hale gelmedi.${q(m[1])}`],
  [/^the broker did not become healthy on its configured address(?:: ([^]*))?$/, (m) => `Araç yapılandırılmış adresinde sağlıklı hale gelmedi.${q(m[1])}`],
  [/^the record of the closed Kafka port could not be written(?:: ([^]*))?$/, (m) => `Kapatılan Kafka portunun kaydı yazılamadı.${q(m[1])}`],
  [/^the image archive could not be loaded(?:: (.*))?$/, (m) => `İmaj arşivi yüklenemedi.${q(m[1])}`],
  [/^the image could not be named (\S+)(?:: (.*))?$/, (m) => `İmaja ${m[1]} adı verilemedi.${q(m[2])}`],
  [/^the image could not be pulled by its locked digest \(this container engine cannot say beforehand whether the registry is reachable; if the server has no internet access, load the image from the offline package with \.\/install\.sh --stage-infra-images\)(?:: (.*))?$/, (m) => `İmaj kilitli özet (digest) değeriyle indirilemedi. Bu konteyner motoru kayıt defterine erişilip erişilemediğini önceden söyleyemiyor; sunucunun internet erişimi yoksa imajı çevrimdışı paketten ./install.sh --stage-infra-images ile yükleyin.${q(m[1])}`],
  [/^the image could not be pulled by its locked digest(?:: (.*))?$/, (m) => `İmaj kilitli özet (digest) değeriyle indirilemedi.${q(m[1])}`],
  [/^invalid pull reference "(.*)" \(a repository pinned by sha256 digest is required\)$/, (m) => `Geçersiz indirme başvurusu “${m[1]}”: sha256 özetiyle sabitlenmiş bir depo gerekir.`],
  [/^no locked image for this architecture(?:: (.*))?$/, (m) => `Bu mimari için kilitli imaj yok.${q(m[1])}`],
  [/^the new image is not available$/, () => 'Yeni imaj bulunamadı.'],
  [/^the new image does not match the release lock \(image ID differs\); nothing was changed$/, () => 'Yeni imaj sürüm kilidiyle eşleşmiyor (imaj kimliği farklı); hiçbir şey değiştirilmedi.'],
  [/^the target image is not in the release lock$/, () => 'Hedef imaj sürüm kilidinde yok.'],
  [/^the settings files of this release are missing$/, () => 'Bu sürümün ayar dosyaları bulunamadı.'],
  [/^no release block$/, () => 'Bu sürümün tanım bloğu bulunamadı.'],
  [/^step (\S+) is not automated in this build$/, (m) => `${m[1]} adımı bu derlemede otomatik değil.`],
  [/^unknown or unsupported infrastructure service$/, () => 'Bilinmeyen ya da desteklenmeyen altyapı servisi.'],
  [/^the update was refused$/, () => 'Güncelleme reddedildi.'],
  [/^the state changed after the preview$/, () => 'Önizlemeden sonra durum değişti; önizlemeyi yenileyin.'],
  [/^Onay gerekli$/, () => 'Onay gerekli: aşağıdaki metni okuyup adıyla onaylayın.'],
  // the PostgreSQL and helper-image steps (internal/updater/infra_postgres.go, infra_helpers.go, infra_image.go)
  [/^after the way back the database identity is not the recorded one(?: \((.*)\))?$/, (m) => `Geri dönüşten sonra veritabanı kimliği kayıtlı kimlik değil.${q(m[1])}`],
  [/^not running$/, () => 'Çalışmıyor.'],
  [/^not the signed image$/, () => 'İmzalı imaj değil.'],
  [/^restore running$/, () => 'Bir geri yükleme sürüyor.'],
  [/^the database identity changed \(system identifier (\S+) -> (\S+), timeline (\S+) -> (\S+)\)$/, (m) => `Veritabanı kimliği değişti (sistem tanıtıcısı ${m[1]} → ${m[2]}, zaman çizgisi ${m[3]} → ${m[4]}).`],
  [/^the loaded image is not the signed image of this release; nothing was changed$/, () => 'Yüklenen imaj bu sürümün imzalı imajı değil; hiçbir şey değiştirilmedi.'],
  [/^the new container could not be stopped: ([^]*)$/, (m) => `Yeni konteyner durdurulamadı.${q(m[1])}`],
  [/^the old compose line could not be written back: ([^]*)$/, (m) => `Eski compose satırı geri yazılamadı.${q(m[1])}`],
  [/^the old image could not be started: ([^]*)$/, (m) => `Eski imaj başlatılamadı.${q(m[1])}`],
  [/^the old image did not come up: ([^]*)$/, (m) => `Eski imaj açılmadı.${q(m[1])}`],
  [/^the pulled image could not be read back: ([^]*)$/, (m) => `İndirilen imaj geri okunamadı.${q(m[1])}`],
  [/^the pulled image does not match the release lock \(image ID, digest or layers differ\); nothing was changed$/, () => 'İndirilen imaj sürüm kilidiyle eşleşmiyor (imaj kimliği, özet ya da katmanlar farklı); hiçbir şey değiştirilmedi.'],
  [/^this release has no signed record for the image$/, () => 'Bu sürümün bu imaj için imzalı kaydı yok.'],
  [/^unexpected answer: "(.*)"$/, (m) => `Beklenmeyen yanıt.${q(m[1])}`],
  [/^timed out after (\S+)(?:: (.*))?$/, (m) => `${m[1]} sonra zaman aşımına uğradı.${q(m[2])}`],
  // the single-server MinIO step (internal/updater/infra_minio.go); a further step adds its rules here, in the same shape
  [/^no local MinIO$/, () => 'Yerel MinIO konteyneri bulunamadı.'],
  [/^no rendering$/, () => 'Bu sürümün MinIO tanımı alınamadı.'],
  [/^no verdict$/, () => 'Sağlık kapısı bir sonuç vermedi.'],
  [/^archive checksum mismatch$/, () => 'İmaj arşivinin SHA-256 özeti SHA256SUMS ile uyuşmuyor.'],
  [/^the MinIO container does not exist$/, () => 'MinIO konteyneri yok.'],
  [/^the MinIO swap is not in a state that accepts this call$/, () => 'MinIO değişimi bu çağrıyı kabul eden durumda değil.'],
  [/^cp -a (\S+) (\S+): ([^]*)$/, (m) => `Kopyalama başarısız oldu (${m[1]} → ${m[2]}).${q(m[3])}`],
  [/^the new MinIO could not be started: ([^]*)$/, (m) => `Yeni MinIO başlatılamadı.${q(m[1])}`],
  [/^the new MinIO could not be stopped: ([^]*)$/, (m) => `Yeni MinIO durdurulamadı.${q(m[1])}`],
  [/^the new \.minio\.sys could not be moved aside: ([^]*)$/, (m) => `Yeni .minio.sys kenara alınamadı.${q(m[1])}`],
  [/^the saved \.minio\.sys could not be put back: ([^]*)$/, (m) => `Saklanan .minio.sys geri konamadı.${q(m[1])}`],
  [/^the old files could not be put back: ([^]*)$/, (m) => `Eski dosyalar geri konamadı.${q(m[1])}`],
  [/^the saved copy "(.*)" is missing or not usable: the store cannot be rolled back exactly$/, (m) => `Saklanan kopya “${m[1]}” yok ya da kullanılamıyor; depo birebir geri alınamaz.`],
  // the gateway step of a patch: a gateway that does not come up healthy goes back to the previous image alone, the rest of the release stays (internal/updater/rollout.go)
  [/^the new gateway did not become healthy \((.*)\); the previous gateway runs again$/, (m) => `Yeni ön kapı (gateway) sağlıklı açılmadı; önceki ön kapı yeniden çalışıyor, sürümün geri kalanı yerinde.${q(m[1])}`],
  [/^([^]*?) \(the previous gateway could not be restored: ([^]*)\)$/, (m) => `${lead(m[1])} Önceki ön kapı geri konamadı:${q(m[2])}`],
  [/^([^]*?) \(the previous gateway did not return: ([^]*)\)$/, (m) => `${lead(m[1])} Önceki ön kapı geri dönmedi:${q(m[2])}`],
  [/^([^]*?) \(the previous gateway runs again but \.env could not be reset: ([^]*)\)$/, (m) => `${lead(m[1])} Önceki ön kapı yeniden çalışıyor ama .env eski değerine döndürülemedi:${q(m[2])}`],
  [/^the gateway is renewed by the signed patch, not by Update infrastructure$/, () => 'Ön kapı (gateway) “Altyapıyı güncelle” ile değil, imzalı yamayla yenilenir.'],
  // Texts the service already wrote in Turkish (the refusals of the suite carry a Turkish text next to the English one): kept as they are.
  [/^(?=[^]*[çğıİöşüÇĞÖŞÜ])([^]+)$/, (m) => m[1]],
  [/^(Bilinmeyen servis:.*)$/, (m) => m[1]], // Turkish without a Turkish letter
  // The most generic patterns come last: "<name>: <detail>".
  [/^(\S+): (\S+): (.*)$/, (m) => `${m[1]}: ${m[2]} işlenemedi:${q(m[3])}`],
  [/^(\S+): (.*)$/, (m) => `${m[1]}: işlem başarısız:${q(m[2])}`],
];

// Known sentinel errors (Go: patch.Err*, updater.Err*): the detail is appended as "%w: detail" ("patch: payload digest does not match the signed
// manifest: <image> loaded as <id> but ..."). Because the sentinel text contains spaces the "<name>: <detail>" rules cannot catch it; the sentinel is split off first.
const SENTINELS = [
  'patch: unsupported or malformed package',
  'patch: signature key is not in the trust store',
  'patch: manifest signature verification failed',
  'patch: package carries no signature',
  'patch: payload digest does not match the signed manifest',
  'patch: package SHA-256 does not match the expected value',
  'patch: package exceeds the size limit',
  'patch: not applicable to the installed release',
  'patch: a base layer of the delta patch is not available on this host',
  'patch: signature key has been revoked',
  'the upload was interrupted while the data was being read',
];

/** Translates with the specific rules other than the two generic final ones ("<name>: <detail>"); null if none. */
function specificTR(s: string): string | null {
  for (const [re, fn] of RULES.slice(0, -2)) {
    const m = s.match(re);
    if (m) return fn(m);
  }
  return null;
}

/** Gives the Turkish equivalent if known, null if not. */
export function updaterTextTR(raw: string): string | null {
  const s = (raw || '').trim();
  if (!s) return '';
  for (const sent of SENTINELS) {
    if (s.startsWith(`${sent}: `) || s.startsWith(`${sent} (`)) {
      const head = specificTR(sent);
      if (head === null) break;
      const tail = s.slice(sent.length).replace(/^: /, '').trim();
      const tailTr = specificTR(`X: ${tail}`);
      const detail = tailTr !== null && tailTr.startsWith('X: ') ? ` ${tailTr.slice(3)}` : q(tail);
      return `${head.replace(/\.$/, '')}:${detail}`;
    }
  }
  for (const [re, fn] of RULES) {
    const m = s.match(re);
    if (m) return fn(m);
  }
  return null;
}

/**
 * Error/detail text from the update service. In the English UI as is; in Turkish a known message is translated, an unknown technical detail is given with a translated
 * lead-in sentence and in quotes ("Technical detail (English): ..."), so no bare English fragment is left in the middle of a Turkish sentence.
 */
export function updaterDetail(t: (key: string, vars?: Record<string, string | number>) => string, locale: string, raw: string | undefined | null): string {
  const s = (raw || '').trim();
  if (!s || locale === 'en') return s;
  const tr = updaterTextTR(s);
  if (tr !== null) return tr;
  return t('patch.err.detailQuoted', { text: s });
}
