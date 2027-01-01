// One buyer dialog opening owns its clipboard completions, independently of
// the invoice lease. Closing only invalidates UI feedback, not the OS write.
export function createCopyDialogLifetime(){
 let open=false, version=0;
 return {
  changed(next:boolean){open=next;version++},
  isOpen:()=>open,
  guard(valid:()=>boolean){
   const opening=version;
   return ()=>open&&opening===version&&valid();
  },
 };
}
