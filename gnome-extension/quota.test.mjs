import assert from 'node:assert/strict';
import test from 'node:test';
import {accountQuota, limitName, percent, usageText} from './quota.js';

const daily = {
    scope: 'account', metric: 'requests', window: 'day',
    limit: 100, used: 27, remaining_percent: 73,
};
const key = {...daily, scope: 'key', remaining_percent: 0};

test('the most constrained account limit wins, even when a key is exhausted', () => {
    const rule = {...daily, rule_id: 'team', window: '5h', used: 96.3, remaining_percent: 3.7};
    const observedAt = '2026-12-28T10:05:00Z';
    const snapshot = accountQuota(JSON.stringify({
        buckets: [key, daily, rule], stale: true, observed_at: observedAt,
    }));
    assert.deepEqual(snapshot, {limits: [rule, daily], stale: true, observedAt});
    assert.equal(limitName(rule), 'Requests · 5 hours · team');
    assert.equal(limitName({...daily, window: 'rolling'}), 'Requests · rolling');
});

test('usage rounds to at most two decimal places without padding whole numbers', () => {
    assert.equal(usageText({used: 1.678912, limit: 12.34123}),
        `${(1.68).toLocaleString()} / ${(12.34).toLocaleString()} used`);
    assert.equal(usageText({used: 45.2, limit: 50000}),
        `${(45.2).toLocaleString()} / ${(50000).toLocaleString()} used`);
});

test('missing account limits are distinct from an exhausted account', () => {
    for (const buckets of [[], [key]])
        assert.deepEqual(accountQuota(JSON.stringify({buckets})).limits, []);
    assert.equal(percent(0), '0%');
    assert.equal(percent(0.1), '<1%');
    assert.equal(percent(73.7), '74%');
    assert.equal(percent(100), '100%');
});

test('malformed data cannot produce a misleading progress bar', () => {
    assert.throws(() => accountQuota('invalid'));
    assert.throws(() => accountQuota('{}'));
    for (const value of [null, '12', -1, 101])
        assert.throws(() => accountQuota(JSON.stringify({buckets: [{...daily, remaining_percent: value}]})));
});
