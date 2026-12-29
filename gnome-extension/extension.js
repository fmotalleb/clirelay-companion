import Clutter from 'gi://Clutter';
import Gio from 'gi://Gio';
import GLib from 'gi://GLib';
import St from 'gi://St';

import {Extension} from 'resource:///org/gnome/shell/extensions/extension.js';
import {BarLevel} from 'resource:///org/gnome/shell/ui/barLevel.js';
import * as Main from 'resource:///org/gnome/shell/ui/main.js';
import * as PanelMenu from 'resource:///org/gnome/shell/ui/panelMenu.js';
import * as PopupMenu from 'resource:///org/gnome/shell/ui/popupMenu.js';

import {accountQuota, limitName, percent} from './quota.js';

function findAgent() {
    // The login session may have a different PATH from an interactive shell.
    const user = GLib.build_filenamev([GLib.get_home_dir(), '.local', 'bin', 'cliagent']);
    return [user, GLib.find_program_in_path('cliagent'), '/usr/local/bin/cliagent']
        .find(path => path && GLib.path_is_absolute(path) &&
            GLib.file_test(path, GLib.FileTest.IS_EXECUTABLE));
}

function column(styleClass) {
    const box = new St.BoxLayout({style_class: styleClass});
    if ('orientation' in box)
        box.orientation = Clutter.Orientation.VERTICAL;
    else
        box.vertical = true;
    return box;
}

function timestamp(value) {
    const date = new Date(value);
    return Number.isFinite(date.getTime())
        ? date.toLocaleString(undefined, {month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit'})
        : '';
}

function setLevel(bar, value, stale) {
    bar.value = value / 100;
    bar.style_class = 'barlevel clirelay-level';
    if (stale)
        bar.add_style_class_name('clirelay-stale');
    else if (value < 15)
        bar.add_style_class_name('clirelay-low');
}

function limitRow(bucket, stale) {
    const row = column('clirelay-row');
    const heading = new St.BoxLayout({style_class: 'clirelay-heading'});
    heading.add_child(new St.Label({text: limitName(bucket), x_expand: true}));
    heading.add_child(new St.Label({
        text: `${percent(bucket.remaining_percent)} left`, style_class: 'clirelay-strong',
    }));
    row.add_child(heading);
    const bar = new BarLevel();
    setLevel(bar, bucket.remaining_percent, stale);
    row.add_child(bar);

    const format = n => n.toLocaleString(undefined, {maximumSignificantDigits: 8});
    const usage = `${format(bucket.used)} / ${format(bucket.limit)} used`;
    const reset = timestamp(bucket.resets_at);
    row.add_child(new St.Label({
        text: reset ? `${usage} · Resets ${reset}` : usage, style_class: 'clirelay-detail',
    }));
    return row;
}

export default class QuotaExtension extends Extension {
    enable() {
        this._button = new PanelMenu.Button(0.5, 'CLIRelay quota');
        const panel = new St.BoxLayout({style_class: 'clirelay-panel'});
        this._icon = new St.Icon({style_class: 'system-status-icon'});
        this._bar = new BarLevel({y_align: Clutter.ActorAlign.CENTER});
        this._label = new St.Label({y_align: Clutter.ActorAlign.CENTER});
        panel.add_child(this._icon);
        panel.add_child(this._bar);
        panel.add_child(this._label);
        this._button.add_child(panel);

        const item = new PopupMenu.PopupBaseMenuItem({activate: false, hover: false, can_focus: false});
        const box = column('clirelay-menu');
        box.add_child(new St.Label({text: 'CLIRelay account quota', style_class: 'clirelay-strong'}));
        const scroll = new St.ScrollView({style_class: 'clirelay-scroll'});
        scroll.set_policy(St.PolicyType.NEVER, St.PolicyType.AUTOMATIC);
        this._rows = column('clirelay-rows');
        if (scroll.set_child)
            scroll.set_child(this._rows);
        else
            scroll.add_actor(this._rows);
        box.add_child(scroll);
        this._status = new St.Label({style_class: 'clirelay-detail'});
        box.add_child(this._status);
        item.add_child(box);
        this._button.menu.addMenuItem(item);
        this._button.menu.connect('open-state-changed', (_menu, open) => {
            if (open)
                this._refresh();
        });
        this._show(null, 'Reading quota…');
        Main.panel.addToStatusArea(this.uuid, this._button);
        this._refresh();
        this._timer = GLib.timeout_add_seconds(GLib.PRIORITY_DEFAULT, 60, () => {
            this._refresh();
            return GLib.SOURCE_CONTINUE;
        });
    }

    _refresh() {
        if (this._process)
            return;
        const agent = findAgent();
        if (!agent) {
            this._show(null, 'cliagent is not installed');
            return;
        }
        try {
            this._process = Gio.Subprocess.new([agent, 'quota', '--json'],
                Gio.SubprocessFlags.STDOUT_PIPE | Gio.SubprocessFlags.STDERR_PIPE);
        } catch {
            this._show(null, 'Could not start cliagent');
            return;
        }
        this._timeout = GLib.timeout_add_seconds(GLib.PRIORITY_DEFAULT, 10, () => {
            this._timeout = 0;
            this._process.force_exit();
            return GLib.SOURCE_REMOVE;
        });
        this._process.communicate_utf8_async(null, null, (process, result) => {
            if (this._process !== process)
                return;
            this._process = null;
            if (this._timeout)
                GLib.Source.remove(this._timeout);
            this._timeout = 0;
            let snapshot = null;
            let message = 'Waiting for the cliagent daemon';
            try {
                const [, output, error] = process.communicate_utf8_finish(result);
                if (process.get_successful())
                    snapshot = accountQuota(output);
                else if (error.includes('passphrase vault locked'))
                    message = 'The cliagent vault requires a passphrase';
                else if (error.includes('run cliagent setup first'))
                    message = 'cliagent setup is incomplete';
                else if (error.includes('quota unavailable'))
                    message = 'Waiting for the first quota snapshot';
            } catch {
                message = 'Could not read quota from cliagent';
            }
            this._show(snapshot, message);
        });
    }

    _show(snapshot, message) {
        const first = snapshot?.limits[0];
        const stale = snapshot?.stale;
        this._icon.icon_name = stale ? 'dialog-warning-symbolic' : 'utilities-terminal-symbolic';
        this._label.text = first ? percent(first.remaining_percent) : '—';
        setLevel(this._bar, first?.remaining_percent ?? 0, stale);
        this._rows.get_parent().visible = Boolean(first);
        this._rows.destroy_all_children();
        if (snapshot) {
            for (const bucket of snapshot.limits)
                this._rows.add_child(limitRow(bucket, stale));
            message = first ? `Updated ${timestamp(snapshot.observedAt)}` : 'No account limits reported';
            if (stale)
                message = `Stale data · ${message}`;
        }
        this._status.text = message;
        const summary = first ? `${limitName(first)}, ${this._label.text} left. ` : '';
        this._button.accessible_name = `CLIRelay account quota. ${summary}${message}`;
    }

    disable() {
        GLib.Source.remove(this._timer);
        if (this._timeout)
            GLib.Source.remove(this._timeout);
        this._timeout = 0;
        this._process?.force_exit();
        this._process = null;
        this._button.destroy();
        this._button = this._bar = this._icon = this._label = this._rows = this._status = null;
    }
}
