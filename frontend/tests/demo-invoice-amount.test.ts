import assert from 'node:assert/strict';
import test from 'node:test';
import {demoInvoiceAmountAllowed} from '../src/demo-invoice-amount.ts';

test('new guest invoices respect exact configured endpoints and reject malformed amounts',()=>{
 const allowed=(value:string)=>demoInvoiceAmountAllowed(value,'0.05','21.09');
 for(const value of ['0.05','0.5','21','21.09'])assert.equal(allowed(value),true,value);
 for(const value of ['0.04','21.10','01.00','0','0.050','0,05','1e0',' 1','+1','1\n'])assert.equal(allowed(value),false,value);
 assert.equal(demoInvoiceAmountAllowed('5.00','8.00','2.00'),false);
 assert.equal(demoInvoiceAmountAllowed('5.00','invalid','10.00'),false);
});
