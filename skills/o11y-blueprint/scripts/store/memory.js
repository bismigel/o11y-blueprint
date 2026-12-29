import { LAYERS } from '../schema.js';
export class MemoryGraphStore {
  constructor(blueprint){ this._bp=null; if(blueprint!==undefined) this.replace(blueprint); }
  replace(blueprint){ this._bp=blueprint==null?null:structuredClone(blueprint); return this; }
  getBlueprint(){ return this._bp?structuredClone(this._bp):null; }
  getNodes(){ if(!this._bp) return []; return LAYERS.flatMap(l=>(this._bp.layers?.[l]?.nodes??[]).map(n=>({...structuredClone(n), layer:l}))); }
  getEdges(){ if(!this._bp) return []; return LAYERS.flatMap(l=>(this._bp.layers?.[l]?.edges??[]).map(e=>({...structuredClone(e), layer:l}))); }
}
export default MemoryGraphStore;
