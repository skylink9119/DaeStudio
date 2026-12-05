// SPDX-License-Identifier: GPL-3.0-only

'use strict';
'require rpc';

const callStatus = rpc.declare({
	object: 'luci.daestudio',
	method: 'status',
	expect: { '': {} }
});

const callService = rpc.declare({
	object: 'luci.daestudio',
	method: 'service',
	params: [ 'target', 'action' ],
	expect: { '': {} }
});

const callLogs = rpc.declare({
	object: 'luci.daestudio',
	method: 'core_logs',
	expect: { '': {} }
});

const listConfigs = rpc.declare({
	object: 'luci.daestudio',
	method: 'list_openclash_configs'
});

const readConfig = rpc.declare({
	object: 'luci.daestudio',
	method: 'read_openclash_config',
	params: [ 'filename' ]
});

let stylesInstalled = false;

function installStyles() {
	if (stylesInstalled || document.getElementById('daestudio-studio-styles'))
		return;
	const link = document.createElement('link');
	link.id = 'daestudio-studio-styles';
	link.rel = 'stylesheet';
	link.href = L.resource('daestudio/luci/studio.css') + (L.env.resource_version ? '?v=' + L.env.resource_version : '');
	document.head.appendChild(link);
	stylesInstalled = true;
}

return {
	status: callStatus,
	service: callService,
	logs: callLogs,
	listConfigs: listConfigs,
	readConfig: readConfig,
	installStyles: installStyles
};
