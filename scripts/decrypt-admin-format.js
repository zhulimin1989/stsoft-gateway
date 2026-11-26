#!/usr/bin/env node
// 严格镜像 admin/apps/api/src/common/utils/gateway-secret.ts 的解密路径,
// 算法 / 常量 / 字段拼接 / base64 顺序 全部跟 admin decryptGatewayLocalSecret
// 字节对齐。验证某个 secret 能否解开某段 ciphertext — 排除"gateway 自己
// 实现的 LocalKMSDecryptor 跟 admin 有不可见差异"的怀疑。
//
// 用法:
//   node scripts/decrypt-admin-format.js '<ciphertext>' '<secret>'
//
// stdout: 明文
// stderr: 错误信息
// 退出码: 0=成功 / 2=参数错 / 3=解密失败

const { createCipheriv, createDecipheriv, hkdfSync, randomBytes } = require('crypto');

// 常量 — 全部跟 admin gateway-secret.ts 严格对齐
const ALGORITHM = 'aes-256-gcm';
const LOCAL_KMS_PREFIX = 'local:';
const LOCAL_KMS_SALT = 'gw-vendor-key-v1';
const LOCAL_KMS_INFO = 'aes-256-gcm';
const LOCAL_KMS_NONCE_LEN = 12;

function deriveGatewayLocalKey(secret) {
  return Buffer.from(hkdfSync(
    'sha256',
    Buffer.from(secret, 'utf8'),
    Buffer.from(LOCAL_KMS_SALT, 'utf8'),
    Buffer.from(LOCAL_KMS_INFO, 'utf8'),
    32,
  ));
}

function encryptGatewayLocalSecret(plaintext, secret) {
  if (!secret.trim()) {
    throw new Error('KMS_HMAC_SECRET is required for gateway local encryption');
  }
  const derived = deriveGatewayLocalKey(secret);
  const nonce = randomBytes(LOCAL_KMS_NONCE_LEN);
  const cipher = createCipheriv(ALGORITHM, derived, nonce);
  const encrypted = Buffer.concat([
    cipher.update(plaintext, 'utf8'),
    cipher.final(),
  ]);
  const tag = cipher.getAuthTag();
  const blob = Buffer.concat([nonce, encrypted, tag]);
  return `enc:${LOCAL_KMS_PREFIX}${blob.toString('base64')}`;
}

function decryptGatewayLocalSecret(ciphertext, secret) {
  if (!secret.trim()) {
    throw new Error('KMS_HMAC_SECRET is required for gateway local decryption');
  }
  const payload = ciphertext.startsWith('enc:')
    ? ciphertext.slice('enc:'.length)
    : ciphertext;
  if (!payload.startsWith(LOCAL_KMS_PREFIX)) {
    throw new Error("gateway local secret is missing 'local:' prefix");
  }
  const blob = Buffer.from(payload.slice(LOCAL_KMS_PREFIX.length), 'base64');
  if (blob.length < LOCAL_KMS_NONCE_LEN + 16) {
    throw new Error('gateway local secret is too short');
  }

  const nonce = blob.subarray(0, LOCAL_KMS_NONCE_LEN);
  const encryptedWithTag = blob.subarray(LOCAL_KMS_NONCE_LEN);
  const encrypted = encryptedWithTag.subarray(0, encryptedWithTag.length - 16);
  const tag = encryptedWithTag.subarray(encryptedWithTag.length - 16);
  const decipher = createDecipheriv(ALGORITHM, deriveGatewayLocalKey(secret), nonce);
  decipher.setAuthTag(tag);

  return Buffer.concat([
    decipher.update(encrypted),
    decipher.final(),
  ]).toString('utf8');
}

// --- CLI ---
const args = process.argv.slice(2);

// 自检模式: node decrypt-admin-format.js --selftest
if (args[0] === '--selftest') {
  const secret = 'test-secret-do-not-use-in-prod-12345';
  const plain = 'sk-abcdef0123456789-vendor-key';
  const ct = encryptGatewayLocalSecret(plain, secret);
  const got = decryptGatewayLocalSecret(ct, secret);
  if (got !== plain) {
    console.error(`SELFTEST FAIL: want=${plain} got=${got}`);
    process.exit(1);
  }
  console.log('SELFTEST OK — encrypt + decrypt round-trip matches admin gateway-secret.ts');
  process.exit(0);
}

if (args.length !== 2) {
  console.error('usage: node scripts/decrypt-admin-format.js <ciphertext> <secret>');
  console.error('       node scripts/decrypt-admin-format.js --selftest');
  process.exit(2);
}

const [ciphertext, secret] = args;
try {
  const plain = decryptGatewayLocalSecret(ciphertext, secret);
  process.stdout.write(plain);
  process.stdout.write('\n');
  process.exit(0);
} catch (err) {
  console.error(err.message || String(err));
  process.exit(3);
}
