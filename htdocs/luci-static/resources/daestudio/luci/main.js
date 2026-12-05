// SPDX-License-Identifier: GPL-3.0-only

'use strict';
'require fs';
'require ui';
'require view';
'require view.daestudio.rpc as ds';

const PANEL_PORT = 2023;

function panelUrl() {
	const proto = window.location.protocol === 'https:' ? 'https:' : 'http:';
	return proto + '//' + window.location.hostname + ':' + PANEL_PORT;
}

function badge(text, tone) {
	return E('span', { 'class': 'badge badge-' + (tone || 'info') }, [
		E('i', { 'class': 'dot' }),
		document.createTextNode(text)
	]);
}

function metaItem(label, value) {
	return E('div', { 'class': 'studio-meta-item' }, [
		E('span', { 'class': 'studio-meta-label' }, label),
		E('span', { 'class': 'studio-meta-value' }, value == null || value === '' ? '—' : String(value))
	]);
}

function formatUptime(sec) {
	if (!sec || sec < 0) return '—';
	const h = Math.floor(sec / 3600), m = Math.floor(sec % 3600 / 60), s = sec % 60;
	return (h ? h + 'h ' : '') + m + 'm ' + s + 's';
}

function button(label, cls, onClick) {
	const btn = E('button', { 'class': 'studio-btn ' + (cls || ''), 'type': 'button' }, label);
	btn.addEventListener('click', function(ev) { ev.preventDefault(); return onClick(ev); });
	return btn;
}

return view.extend({
	handleSaveApply: null,
	handleSave: null,
	handleReset: null,

	load: function() {
		return ds.status().catch(function() { return { error: true }; });
	},

	render: function(data) {
		ds.installStyles();
		const self = this;
		const page = E('div', { 'class': 'cbi-map studio-page' });
		let statusData = data;

		/* header */
		page.appendChild(E('div', { 'class': 'studio-header' }, [
			E('div', {}, [
				E('h2', {}, _('DaeStudio')),
				E('p', { 'class': 'studio-header-sub' },
					_('高性能 eBPF 透明代理 · 运行状态、服务开关与面板入口'))
			])
		]));

		/* tabs */
		const tabs = E('div', { 'class': 'studio-tabs' });
		const tabDefs = [ [ 'overview', _('概览') ], [ 'panel', _('面板') ], [ 'logs', _('日志') ] ];
		const tabButtons = {};
		const sections = {};
		tabDefs.forEach(function(def) {
			const key = def[0];
			tabButtons[key] = E('button', { 'class': 'studio-tab', 'type': 'button' }, def[1]);
			sections[key] = E('div');
			tabs.appendChild(tabButtons[key]);
		});
		page.appendChild(tabs);
		tabDefs.forEach(function(def) { page.appendChild(sections[def[0]]); });

		function showTab(key) {
			tabDefs.forEach(function(def) {
				const k = def[0];
				tabButtons[k].classList.toggle('is-active', k === key);
				sections[k].hidden = (k !== key);
			});
			if (key === 'logs') loadLogs();
		}
		tabDefs.forEach(function(def) {
			tabButtons[def[0]].addEventListener('click', function() { showTab(def[0]); });
		});

		/* ---------- Overview ---------- */
		function renderOverview() {
			const s = sections.overview;
			s.replaceChildren();

			if (statusData.error) {
				s.appendChild(E('div', { 'class': 'studio-card' },
					_('无法读取 DaeStudio 状态，请确认 rpcd 已安装 luci.daestudio 桥接脚本。')));
				return;
			}

			// status card
			const statusCard = E('div', { 'class': 'studio-card' });
			const head = E('div', { 'class': 'studio-card-head' });
			head.appendChild(E('div', {}, [
				E('div', { 'class': 'studio-card-title' }, _('状态')),
				E('div', { 'class': 'studio-status-row' }, [
					statusData.coreRunning ? badge(_('核心运行中'), 'ok') : badge(_('核心已停止'), 'stop'),
					statusData.panelHealthy ? badge(_('面板在线'), 'ok') : badge(_('面板离线'), 'warn'),
					statusData.readyForDae ? badge(_('环境就绪'), 'ok') : badge(_('环境待检查'), 'warn')
				])
			]));

			const actions = E('div', { 'class': 'studio-actions' });
			actions.appendChild(button(_('打开面板'), 'ghost', function() {
				window.open(panelUrl(), '_blank', 'noopener,noreferrer');
			}));
			actions.appendChild(button(_('启动'), '', function() { return self._service('panel', 'start'); }));
			actions.appendChild(button(_('停止'), 'danger', function() { return self._service('panel', 'stop'); }));
			actions.appendChild(button(_('重启'), 'neutral', function() { return self._service('panel', 'restart'); }));
			head.appendChild(actions);
			statusCard.appendChild(head);

			statusCard.appendChild(E('div', { 'class': 'studio-meta' }, [
				metaItem(_('面板版本'), statusData.panelVersion),
				metaItem(_('核心版本'), statusData.daeVersion || '—'),
				metaItem(_('核心 PID'), statusData.corePid || '—'),
				metaItem(_('内核'), statusData.kernel),
				metaItem(_('架构'), statusData.arch),
				metaItem(_('配置文件'), statusData.configPath || '/etc/dae/config.dae')
			]));
			s.appendChild(statusCard);

			// service control card (core)
			const coreCard = E('div', { 'class': 'studio-card' });
			coreCard.appendChild(E('div', { 'class': 'studio-card-head' }, E('div', {}, [
				E('div', { 'class': 'studio-card-title' }, _('核心服务')),
				E('p', { 'class': 'studio-card-desc' }, _('直接控制 dae 核心服务脚本（/etc/init.d/dae）。'))
			])));
			const coreActions = E('div', { 'class': 'studio-actions' }, [
				button(_('启动核心'), '', function() { return self._service('core', 'start'); }),
				button(_('停止核心'), 'danger', function() { return self._service('core', 'stop'); }),
				button(_('重载核心'), 'neutral', function() { return self._service('core', 'reload'); })
			]);
			coreCard.appendChild(coreActions);
			s.appendChild(coreCard);

			// checks card
			if (Array.isArray(statusData.checks) && statusData.checks.length) {
				const checkCard = E('div', { 'class': 'studio-card' });
				checkCard.appendChild(E('div', { 'class': 'studio-card-head' }, E('div', {}, [
					E('div', { 'class': 'studio-card-title' }, _('系统检查')),
					E('p', { 'class': 'studio-card-desc' }, _('eBPF / BTF / 内核等运行前置条件。'))
				])));
				const list = E('div', { 'class': 'studio-checks' });
				statusData.checks.forEach(function(c) {
					const tone = [ 'pass', 'warn', 'fail', 'info' ].indexOf(c.status) >= 0 ? c.status : 'info';
					const mark = tone === 'pass' ? '✓' : tone === 'fail' ? '✕' : tone === 'warn' ? '!' : 'i';
					list.appendChild(E('div', { 'class': 'studio-check ' + tone }, [
						E('span', { 'class': 'mark' }, mark),
						E('div', { 'class': 'body' }, [
							E('b', {}, c.title || c.id),
							E('span', {}, (c.current || '') + (c.requirement ? ' · 要求: ' + c.requirement : ''))
						])
					]));
				});
				checkCard.appendChild(list);
				s.appendChild(checkCard);
			}
		}

		/* ---------- Logs ---------- */
		const logBox = E('pre', { 'class': 'studio-log' }, _('加载中…'));
		function loadLogs() {
			logBox.textContent = _('加载中…');
			return ds.logs().then(function(res) {
				const rows = (res && res.logs) || [];
				logBox.textContent = rows.length
					? rows.map(function(l) {
						return '[' + (l.time || '') + '] [' + (l.level || '') + '] ' + (l.message || '');
					}).join('\n')
					: _('暂无日志');
			}).catch(function(e) {
				logBox.textContent = _('读取日志失败：') + (e && e.message ? e.message : String(e));
			});
		}
		(function renderLogs() {
			const s = sections.logs;
			s.replaceChildren();
			const card = E('div', { 'class': 'studio-card' });
			card.appendChild(E('div', { 'class': 'studio-card-head' }, E('div', {}, [
				E('div', { 'class': 'studio-card-title' }, _('核心日志')),
				E('p', { 'class': 'studio-card-desc' }, _('最近 300 条 dae 核心日志。'))
			])));
			card.appendChild(button(_('刷新'), 'neutral', function() { return loadLogs(); }));
			card.appendChild(logBox);
			s.appendChild(card);
		})();

		/* ---------- Panel ---------- */
		(function renderPanel() {
			const s = sections.panel;
			s.replaceChildren();
			const card = E('div', { 'class': 'studio-card' });
			const url = panelUrl();
			const isHttps = window.location.protocol === 'https:';

			if (isHttps) {
				card.appendChild(E('p', { 'class': 'studio-notice' },
					_('当前 LuCI 使用 HTTPS，浏览器安全策略无法内嵌 HTTP 面板。请在新标签页打开：')));
				card.appendChild(E('a', { 'class': 'studio-btn', 'href': url, 'target': '_blank',
					'rel': 'noopener noreferrer' }, _('打开 DaeStudio 面板')));
			} else {
				const frame = E('iframe', {
					'class': 'studio-frame', 'src': url, 'allow': 'clipboard-write',
					'loading': 'lazy'
				});
				self._bridge(frame, url);
				card.appendChild(frame);
			}
			s.appendChild(card);
		})();

		renderOverview();
		showTab('overview');
		return page;
	},

	_service: function(target, action) {
		ui.showModal(null, E('p', {}, _('正在执行 ') + target + ' ' + action + ' …'));
		return ds.service(target, action).then(function(res) {
			ui.hideModal();
			if (!res || !res.ok) {
				ui.showNotification(_('操作失败：') + ((res && res.error) || _('未知错误')));
				return;
			}
			ui.showNotification(res.message || _('操作成功'));
			/* Panel/core take a moment to settle; reload so status cards refresh. */
			setTimeout(function() { window.location.reload(); }, 600);
		}).catch(function(e) {
			ui.hideModal();
			ui.showNotification(_('操作失败：') + (e && e.message ? e.message : String(e)));
		});
	},

	_bridge: function(frame, url) {
		if (this._bridgeHandler)
			window.removeEventListener('message', this._bridgeHandler);
		this._bridgeHandler = function(event) {
			if (!frame.isConnected || event.source !== frame.contentWindow ||
				event.origin !== url || !event.data ||
				!['daestudio.openclash', 'daestudio.core'].includes(event.data.channel))
				return;
			const port = event.ports && event.ports[0];
			if (!port) return;
			let task;
			const data = event.data;
			if (data.channel === 'daestudio.core' && data.method === 'upload') {
				const file = data.file;
				if (!(file instanceof Blob) || file.size > 96 * 1024 * 1024) {
					port.postMessage({ error: _('文件无效或过大') }); port.close(); return;
				}
				const formData = new FormData();
				formData.append('sessionid', L.env.sessionid);
				formData.append('filename', '/tmp/daestudio_upload');
				formData.append('filemode', '0600');
				formData.append('filedata', file);
				task = fetch(L.env.cgi_base + '/cgi-upload', { method: 'POST', body: formData })
					.then(function(response) {
						if (!response.ok) throw new Error('cgi-io HTTP ' + response.status);
						return response.json();
					})
					.then(function(result) {
						if (result.failure || !/^[a-f0-9]{64}$/.test(result.sha256sum) || result.size !== file.size)
							throw new Error(result.message || _('上传校验失败'));
						return { sha256sum: result.sha256sum };
					});
			} else if (data.method === 'list_openclash_configs') {
				task = ds.listConfigs();
			} else if (data.method === 'read_openclash_config') {
				task = ds.readConfig(data.filename);
			} else {
				return;
			}
			task.then(function(result) { port.postMessage({ result: result }); },
				function(err) { port.postMessage({ error: String(err && err.message || err) }); })
				.finally(function() { port.close(); });
		};
		window.addEventListener('message', this._bridgeHandler);
	}
});
