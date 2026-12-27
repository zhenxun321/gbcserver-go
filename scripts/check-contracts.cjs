#!/usr/bin/env node
'use strict';

const fs = require('fs');
const path = require('path');

const vectorsPath = path.resolve(__dirname, '..', 'contracts', 'protocol_vectors.json');

function fail(message) {
  console.error(`[contracts] FAIL: ${message}`);
  process.exit(1);
}

if (!fs.existsSync(vectorsPath)) {
  fail(`Missing contract vectors file: ${vectorsPath}`);
}

let data;
try {
  data = JSON.parse(fs.readFileSync(vectorsPath, 'utf8'));
} catch (err) {
  fail(`Invalid JSON in contracts/protocol_vectors.json: ${err.message}`);
}

if (!data.schemaVersion || typeof data.schemaVersion !== 'string') {
  fail('schemaVersion must be a non-empty string');
}

// 1. Validate checkin streak reward vectors against canonical formula
const checkin = data.checkin;
if (!checkin || !Array.isArray(checkin.streakRewardVectors) || checkin.streakRewardVectors.length === 0) {
  fail('checkin.streakRewardVectors must be a non-empty array');
}
if (checkin.repeatSameDayAllowed !== false) {
  fail('checkin.repeatSameDayAllowed must be false');
}

for (const vec of checkin.streakRewardVectors) {
  const effective = Math.min(Math.max(vec.streak, 1), checkin.maxBonusStreakDays);
  const expected = checkin.basePoints + effective * checkin.perStreakDayBonus;
  if (vec.expectedPoints !== expected) {
    fail(`checkin streak=${vec.streak}: expectedPoints=${vec.expectedPoints}, formula yields ${expected}`);
  }
}

// 2. Validate coupon redemption idempotency contract
const idem = data.couponRedemption && data.couponRedemption.idempotency;
if (!idem) {
  fail('couponRedemption.idempotency is required');
}
if (!idem.sameRequestIdSamePayload || idem.sameRequestIdSamePayload.expectedStatus !== 200 || idem.sameRequestIdSamePayload.expectReplayed !== true) {
  fail('sameRequestIdSamePayload must expect HTTP 200 with expectReplayed=true');
}
if (!idem.sameRequestIdDifferentPayload || idem.sameRequestIdDifferentPayload.expectedStatus !== 409 || idem.sameRequestIdDifferentPayload.expectedErrorCode !== 'request_id_conflict') {
  fail('sameRequestIdDifferentPayload must expect HTTP 409 with request_id_conflict');
}
if (!idem.oneTimeUseNewRequestId || idem.oneTimeUseNewRequestId.expectSuccess !== false) {
  fail('oneTimeUseNewRequestId must expect expectSuccess=false');
}
if (!idem.crossServerId || idem.crossServerId.expectSuccess !== false) {
  fail('crossServerId must expect expectSuccess=false');
}

// 3. Validate plugin protocol headers & endpoints
const proto = data.pluginProtocol;
if (!proto) {
  fail('pluginProtocol is required');
}
if (proto.versionHeader !== 'X-GBC-Plugin-Version') {
  fail(`Unexpected pluginProtocol.versionHeader: ${proto.versionHeader}`);
}
if (proto.requestIdHeader !== 'X-Request-ID') {
  fail(`Unexpected pluginProtocol.requestIdHeader: ${proto.requestIdHeader}`);
}
const requiredEndpoints = ['/handshake', '/heartbeat', '/join/', '/check/', '/logout/', '/api', '/items/sync'];
for (const ep of requiredEndpoints) {
  if (!Array.isArray(proto.endpoints) || !proto.endpoints.includes(ep)) {
    fail(`pluginProtocol.endpoints missing required endpoint: ${ep}`);
  }
}

// 4. Validate session isolation contract
const sess = data.sessionIsolation;
if (!sess || sess.playerSessionHeader !== 'X-Web-Session' || sess.adminSessionHeader !== 'X-Admin-Session' || sess.crossSessionAccepted !== false) {
  fail('sessionIsolation contract must enforce X-Web-Session vs X-Admin-Session isolation');
}

console.log(
  `[contracts] OK: schemaVersion=${data.schemaVersion}, checkinVectors=${checkin.streakRewardVectors.length}, pluginEndpoints=${proto.endpoints.length}`
);
