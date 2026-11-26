#!/usr/bin/env node
// 严格镜像 admin/apps/api/src/common/utils/gateway-secret.ts 的加密路径,
// 算法 / 常量 / 字段拼接 / base64 顺序 全部跟 admin encryptGatewayLocalSecret
// 字节对齐。配合 decrypt-admin-format.js 用 — round-trip 验证算法对齐。
//
// 用法:
//   node scripts/encrypt-admin-format.js <plaintext> <secret>
//
// stdout: 密文 (形如 enc:local:<base64>)
// stderr: 错误信息
// 退出码: 0=成功 / 2=参数错 / 3=加密失败

const { createCipheriv, hkdfSync, randomBytes } = require('crypto');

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

const args = process.argv.slice(2);
if (args.length !== 2) {
  console.error('usage: node scripts/encrypt-admin-format.js <plaintext> <secret>');
  process.exit(2);
}

const [plaintext, secret] = args;
try {
  const ct = encryptGatewayLocalSecret(plaintext, secret);
  process.stdout.write(ct);
  process.stdout.write('\n');
  process.exit(0);
} catch (err) {
  console.error(err.message || String(err));
  process.exit(3);
}
