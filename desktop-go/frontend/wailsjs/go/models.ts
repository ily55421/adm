export namespace main {
	
	export class AgentStatus {
	    running: boolean;
	    pid?: number;
	    shared: boolean;
	    message: string;
	
	    static createFrom(source: any = {}) {
	        return new AgentStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.running = source["running"];
	        this.pid = source["pid"];
	        this.shared = source["shared"];
	        this.message = source["message"];
	    }
	}
	export class DesktopInfo {
	    appName: string;
	    version: string;
	    runtime: string;
	    frontend: string;
	    agentSource: string;
	
	    static createFrom(source: any = {}) {
	        return new DesktopInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.appName = source["appName"];
	        this.version = source["version"];
	        this.runtime = source["runtime"];
	        this.frontend = source["frontend"];
	        this.agentSource = source["agentSource"];
	    }
	}

}

