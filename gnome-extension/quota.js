// Account limits overlap. The first row is the tightest constraint, not a sum.
export function accountQuota(output) {
    const {buckets, stale, observed_at: observedAt} = JSON.parse(output);
    const limits = buckets.filter(b => b.scope === 'account');
    for (const b of limits) {
        if (!Number.isFinite(b.remaining_percent) || b.remaining_percent < 0 ||
            b.remaining_percent > 100 || !Number.isFinite(b.limit) || b.limit <= 0 ||
            !Number.isFinite(b.used) || b.used < 0)
            throw new Error('Invalid quota bucket');
    }
    limits.sort((a, b) => a.remaining_percent - b.remaining_percent);
    return {limits, stale, observedAt};
}

const quotaNumber = new Intl.NumberFormat(undefined, {maximumFractionDigits: 2});

export function usageText({used, limit}) {
    return `${quotaNumber.format(used)} / ${quotaNumber.format(limit)} used`;
}

export function percent(value) {
    if (value > 0 && value < 1)
        return '<1%';
    return `${Math.round(value)}%`;
}

export function limitName(bucket) {
    const metric = {cost: 'Cost', tokens: 'Tokens', requests: 'Requests'}[bucket.metric];
    const period = {
        '5h': '5 hours', day: 'Daily', week: 'Weekly', month: 'Monthly', lifetime: 'Lifetime',
    }[bucket.window];
    const rule = bucket.rule_id ? ` · ${bucket.rule_id}` : '';
    return `${metric ?? bucket.metric} · ${period ?? bucket.window}${rule}`;
}
